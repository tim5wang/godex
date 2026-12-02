import { useQuery } from "@tanstack/react-query";
import { Tag, Typography } from "antd";
import { useI18n } from "../../i18n";
import { getWorkArchitecturePreview, listWorkArchitectureDeliveries, workContextQueryKey, type ArchitectureDeliveryCard } from "../../lib/apiWorkContext";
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
 * History is kept short on purpose: every other open draft, plus only the newest ruled-on
 * one (the one a withdraw would act on). Twelve rows of "published" is a log, not a prompt.
 */
export function ArchitectureDeliveries({ contextId }: { contextId: string }) {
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
  if (!cards.length) return null;
  const latestRuled = cards.find((card) => card.status !== "draft");
  // A card this client cannot interpret is never dropped: its summary is all the owner gets.
  const understood = (card: ArchitectureDeliveryCard) => card.schema_version === 1 && card.component === "form";
  const rest = cards.filter((card) => card !== pending && (card.status === "draft" || card === latestRuled || !understood(card)));
  const label = (card: ArchitectureDeliveryCard) => (card.schema_version === 1 && card.component === "form"
    ? `${t("chat.capabilities.draftTitle")} · ${t(`chat.capabilities.draftStatuses.${card.status}`)}`
    : card.summary);
  const button = (card: ArchitectureDeliveryCard) => (card.evidence.kind === "architecture_preview" && card.evidence.resource_id === contextId
    ? <ArchitectureDeliveryButton token={token || null} delivery={card.evidence} /> : null);

  // One keyed list, pending first, with the button always the item's first child. Publishing a
  // draft turns it from "pending" into "latest ruled" in place; were the two rendered in
  // separate branches, the button would remount at that moment and close the very dialog the
  // owner just published from.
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
