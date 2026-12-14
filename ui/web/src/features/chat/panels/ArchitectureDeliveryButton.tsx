import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Descriptions, List, Modal, Popconfirm, Space, Spin, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { applyWorkArchitecturePreview, getWorkArchitecturePreview, workContextQueryKey, type WorkArchitecturePreview } from "../../../lib/apiWorkContext";
import { formatTimelineTime } from "../../../lib/timelineUtils";
import type { DeliveryRef } from "../../../lib/typesAgent";
import { useNodeContextStore } from "../../../store/nodeContext";
import { UiCardView } from "../../../components/UiCardView";
import { BlueprintCanvas } from "../../workdesktop/BlueprintCanvas";
import { buildBlueprint } from "../../workdesktop/blueprintModel";
import { draftStatusMessageKey } from "../../workdesktop/blueprintDraftStatus";

export function ArchitectureDeliveryButton({ token, delivery }: { token: string | null; delivery: DeliveryRef }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button size="small" onClick={() => setOpen(true)}>{t("chat.capabilities.openDraft")}</Button>
      {open ? <ArchitectureDeliveryModal token={token} delivery={delivery} onClose={() => setOpen(false)} /> : null}
    </>
  );
}

function ArchitectureDeliveryModal({ token, delivery, onClose }: {
  token: string | null;
  delivery: DeliveryRef;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const nodeId = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const previewKey = workContextQueryKey(token, nodeId, "architecture-preview", delivery.resource_id, delivery.id);
  const query = useQuery({
    queryKey: previewKey,
    queryFn: () => getWorkArchitecturePreview(token, delivery.resource_id, delivery.id),
    gcTime: 0,
    retry: false,
  });
  const preview = query.data;
  const apply = useMutation({
    mutationFn: (operation: "commit" | "withdraw") =>
      applyWorkArchitecturePreview(token, delivery.resource_id, delivery.id, operation, preview?.delivery?.revision),
    onSuccess: (result, operation) => {
      queryClient.setQueryData<WorkArchitecturePreview>(previewKey, (current) => current && {
        ...current, preview_status: operation === "commit" ? "committed" : "withdrawn",
        delivery: current.delivery && { ...current.delivery, revision: result.architecture.revision,
          status: operation === "commit" ? "committed" : "withdrawn" },
      });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, nodeId, "detail", delivery.resource_id) });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, nodeId, "architecture-deliveries", delivery.resource_id) });
    },
  });
  const status = preview?.preview_status ?? "draft";
  const operation = status === "committed" ? "withdraw" : "commit";
  const canApply = status === "committed" ||
    (status === "draft" && preview && Date.parse(preview.expires_at) > Date.now());
  const card = preview?.delivery;
  const knownCard = card?.schema_version === 1 && card.component === "form";
  return (
    <Modal open width={760} title={t("chat.capabilities.draftTitle")} onCancel={onClose} footer={null}>
      {query.isFetching ? <Spin /> : query.isError ? (
        <Alert type="error" showIcon message={query.error.message} />
      ) : card && !knownCard ? <Typography.Text>{card.summary}</Typography.Text> : preview ? (
        <>
          <Descriptions size="small" column={1} items={[
            { key: "revision", label: t("chat.capabilities.draftBaseRevision"), children: preview.base_revision },
            { key: "expires", label: t("chat.capabilities.draftExpires"), children: formatTimelineTime(preview.expires_at) },
            { key: "status", label: t("chat.capabilities.draftStatus"), children: t(draftStatusMessageKey(status)) },
          ]} />
          {/* The draft as it would be drawn: an owner ruling on a flowchart should see the
              flowchart, not only the list of rows it is made of. `wd-bp` scopes the palette. */}
          <div className="wd-bp">
            <BlueprintCanvas
              blueprint={buildBlueprint({ architecture: preview.architecture })}
              maxHeight={360}
              labels={{ zoomIn: t("workDesktop.blueprintZoomIn"), zoomOut: t("workDesktop.blueprintZoomOut"), fit: t("workDesktop.blueprintFit"), rendering: t("workDesktop.blueprintRendering"), failed: t("workDesktop.blueprintRenderFailed") }}
            />
          </div>
          <List
            size="small"
            dataSource={preview.architecture.nodes}
            rowKey="id"
            renderItem={(node) => (
              <List.Item>
                <List.Item.Meta
                  title={node.name}
                  description={(
                    <Space direction="vertical" size={2}>
                      <Typography.Text type="secondary">
                        {node.kind}{node.parent_id ? ` · ${t("chat.capabilities.draftParent", { id: node.parent_id })}` : ""}
                      </Typography.Text>
                      {node.paths?.length ? <Typography.Text code>{node.paths.join(", ")}</Typography.Text> : null}
                      {node.note ? <Typography.Text>{node.note}</Typography.Text> : null}
                    </Space>
                  )}
                />
              </List.Item>
            )}
          />
          {canApply && knownCard ? (
            <UiCardView
              key={operation}
              card={{ kind: "form", title: t(`chat.capabilities.confirmDraft.${operation}`), fields: [{
                name: "decision", type: "select", required: true,
                label: t("chat.capabilities.draftStatus"),
                options: [{ label: t(`chat.capabilities.applyDraft.${operation}`), value: operation }],
              }] }}
              submitting={apply.isPending}
              labels={{ cardSubmit: t(`chat.capabilities.applyDraft.${operation}`) }}
              onSubmitCard={(response) => {
                if ((JSON.parse(response) as { decision?: string }).decision === operation) apply.mutate(operation);
              }}
            />
          ) : canApply && !card ? (
            <Popconfirm
              title={t(`chat.capabilities.confirmDraft.${operation}`)}
              okText={t(`chat.capabilities.applyDraft.${operation}`)}
              onConfirm={() => apply.mutate(operation)}
            >
              <Button type="primary" loading={apply.isPending}>{t(`chat.capabilities.applyDraft.${operation}`)}</Button>
            </Popconfirm>
          ) : null}
          {apply.error ? <Alert type="error" showIcon message={apply.error.message} /> : null}
        </>
      ) : null}
    </Modal>
  );
}
