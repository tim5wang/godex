import { useRef } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Popconfirm, Space, Tag, Typography } from "antd";
import { useI18n } from "../../i18n";
import { discardWorkArchitecturePreview, getWorkArchitecturePreview, listWorkArchitectureDeliveries, workContextQueryKey, type ArchitectureDeliveryCard } from "../../lib/apiWorkContext";
import { useNodeContextStore } from "../../store/nodeContext";
import { useSettingsStore } from "../../store/settings";
import { ArchitectureDeliveryButton } from "../chat/panels/ArchitectureDeliveryButton";
import { BlueprintCanvas } from "./BlueprintCanvas";
import { buildBlueprint } from "./blueprintModel";

function useDeliveries(contextId: string) {
  const token = useSettingsStore((state) => state.token);
  const node = useNodeContextStore((state) => state.nodeID);
  const { data } = useQuery({
    queryKey: workContextQueryKey(token, node, "architecture-deliveries", contextId),
    queryFn: () => listWorkArchitectureDeliveries(token || null, contextId),
    refetchInterval: 15_000,
    retry: false,
  });
  return Array.isArray(data) ? data : [];
}

const isKnownDraft = (card: ArchitectureDeliveryCard, contextId: string) =>
  card.status === "draft" && card.schema_version === 1 && card.component === "form" &&
  card.evidence.kind === "architecture_preview" && card.evidence.resource_id === contextId &&
  Date.parse(card.expires_at) > Date.now();

/** The newest draft the owner can still publish, if any. */
export function usePendingArchitectureDraft(contextId: string): ArchitectureDeliveryCard | undefined {
  return useDeliveries(contextId).find((card) => isKnownDraft(card, contextId));
}

/**
 * Drafts the agent saved for this desktop.
 *
 * The draft waiting for a ruling is DRAWN here, not just named: the owner is deciding on a
 * picture, and a row that says "architecture draft · draft" with a button asks them to open a
 * dialog to find out what they are being asked. Publishing still happens in the dialog, which
 * owns the versioned confirmation form.
 *
 * Only what still needs the owner is listed. Once a blueprint is published, the published
 * map above IS the record, so ruled-on drafts are not repeated here. A draft the blueprint has
 * moved past ("stale") cannot be published any more; it gets one quiet row saying so and a
 * discard button, instead of a second picture next to the real one.
 */
export function ArchitectureDeliveries({ contextId, revision }: { contextId: string; revision: number }) {
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const node = useNodeContextStore((state) => state.nodeID);
  const cards = useDeliveries(contextId);
  const pending = cards.find((card) => isKnownDraft(card, contextId));
  const preview = useQuery({
    queryKey: workContextQueryKey(token, node, "architecture-preview-inline", contextId, pending?.evidence.id),
    queryFn: () => getWorkArchitecturePreview(token || null, contextId, pending!.evidence.id),
    enabled: !!pending,
    retry: false,
  });
  const queryClient = useQueryClient();
  const discard = useMutation({
    mutationFn: (previewId: string) => discardWorkArchitecturePreview(token || null, contextId, previewId),
    onSettled: () => void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, node, "architecture-deliveries", contextId) }),
  });
  // Rows this mount has offered as publishable. Publishing happens inside the row's dialog, so
  // the row must outlive the status change or the dialog closes under the owner's hands.
  const offered = useRef(new Set<string>());
  if (pending) offered.current.add(pending.evidence.id);
  if (!cards.length) return null;
  // A card this client cannot interpret is never dropped: its summary is all the owner gets.
  const understood = (card: ArchitectureDeliveryCard) => card.schema_version === 1 && card.component === "form";
  const rest = cards.filter((card) => card !== pending && (
    card.status === "draft" || card.status === "stale" || !understood(card) || offered.current.has(card.evidence.id) ||
    // The publication that produced the current blueprint stays reachable: it is the one a
    // withdraw can still undo. Older ones could only fail with a conflict.
    (card.status === "committed" && card.revision === revision)
  ));
  const label = (card: ArchitectureDeliveryCard) => (!understood(card) ? card.summary
    : card.status === "stale" ? t("workDesktop.blueprintDraftStale")
    : `${t("chat.capabilities.draftTitle")} · ${t(`chat.capabilities.draftStatuses.${card.status}`)}`);
  const ours = (card: ArchitectureDeliveryCard) => card.evidence.kind === "architecture_preview" && card.evidence.resource_id === contextId;
  const button = (card: ArchitectureDeliveryCard) => (ours(card) ? (
    <Space size={4}>
      {/* The dialog is always the first child: publishing must not remount it. */}
      <ArchitectureDeliveryButton token={token || null} delivery={card.evidence} />
      {(card.status === "draft" || card.status === "stale") && understood(card) ? (
        <Popconfirm title={t("workDesktop.blueprintDraftDiscardConfirm")} okText={t("workDesktop.blueprintDraftDiscard")} onConfirm={() => discard.mutate(card.evidence.id)}>
          <Button size="small" danger type="text" data-testid="wd-blueprint-draft-discard" loading={discard.isPending && discard.variables === card.evidence.id}>{t("workDesktop.blueprintDraftDiscard")}</Button>
        </Popconfirm>
      ) : null}
    </Space>
  ) : null);

  // One keyed list, pending first, so a row keeps its identity when its status changes.
  const items = pending ? [pending, ...rest] : rest;
  return (
    <div className="wd-bp-drafts">
      {items.map((card) => (
        <div key={card.evidence.id} className={card === pending ? "wd-bp wd-bp-draft" : "wd-bp-draft-item"} data-testid={card === pending ? "wd-blueprint-draft" : undefined}>
          <div className="wd-bp-draft-row">
            {card === pending ? (
              <span className="wd-bp-draft-title">
                <Tag color="gold">{t("workDesktop.blueprintDraftTag")}</Tag>
                <Typography.Text type="secondary">{t("workDesktop.blueprintDraftHint")}</Typography.Text>
              </span>
            ) : <Typography.Text type="secondary">{label(card)}</Typography.Text>}
            {button(card)}
          </div>
          {card === pending && preview.data ? (
            <BlueprintCanvas
              blueprint={buildBlueprint({ architecture: preview.data.architecture })}
              maxHeight={360}
              labels={{ zoomIn: t("workDesktop.blueprintZoomIn"), zoomOut: t("workDesktop.blueprintZoomOut"), fit: t("workDesktop.blueprintFit"), rendering: t("workDesktop.blueprintRendering"), failed: t("workDesktop.blueprintRenderFailed") }}
            />
          ) : null}
        </div>
      ))}
    </div>
  );
}
