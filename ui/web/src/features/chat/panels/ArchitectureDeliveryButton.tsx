import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, Button, Descriptions, List, Modal, Space, Spin, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { getWorkArchitecturePreview } from "../../../lib/apiWorkContext";
import { formatTimelineTime } from "../../../lib/timelineUtils";
import type { DeliveryRef } from "../../../lib/typesAgent";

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
  const query = useQuery({
    queryKey: ["work-architecture-preview", token, delivery.resource_id, delivery.id],
    queryFn: () => getWorkArchitecturePreview(token, delivery.resource_id, delivery.id),
    gcTime: 0,
    retry: false,
  });
  const preview = query.data;
  return (
    <Modal open title={t("chat.capabilities.draftTitle")} onCancel={onClose} footer={null}>
      {query.isFetching ? <Spin /> : query.isError ? (
        <Alert type="error" showIcon message={query.error.message} />
      ) : preview ? (
        <>
          <Descriptions size="small" column={1} items={[
            { key: "revision", label: t("chat.capabilities.draftBaseRevision"), children: preview.base_revision },
            { key: "expires", label: t("chat.capabilities.draftExpires"), children: formatTimelineTime(preview.expires_at) },
          ]} />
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
        </>
      ) : null}
    </Modal>
  );
}
