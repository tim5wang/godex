import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Descriptions, Modal, Spin, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { approveAgentTemplateDraft, getAgentTemplateDraft, type AgentTemplate, type AgentTemplateDraft } from "../../../lib/apiAgent";
import type { DeliveryRef } from "../../../lib/typesAgent";
import { useNodeContextStore } from "../../../store/nodeContext";

export function TemplateDraftDeliveryButton({ token, delivery }: { token: string | null; delivery: DeliveryRef }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const nodeId = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const key = ["agent-template-draft", token, nodeId, delivery.id];
  const query = useQuery({
    queryKey: key,
    queryFn: () => getAgentTemplateDraft(token, delivery.id),
    enabled: open,
    retry: false,
  });
  const approve = useMutation({
    mutationFn: () => approveAgentTemplateDraft(token, delivery.id),
    onSuccess: (published) => {
      queryClient.setQueryData<AgentTemplateDraft>(key, (draft) => draft && { ...draft, published });
      void queryClient.invalidateQueries({ queryKey: ["agent-templates", token] });
    },
  });
  const draft = !query.isFetching && !query.isError ? query.data : undefined;
  const before = draft?.before?.template;
  const proposed = draft?.proposed.template;
  const fields = Object.keys({ ...before, ...proposed }).filter((field) => field !== "source");
  const changed = fields.flatMap((field) => {
    const name = field as keyof AgentTemplate;
    const previous = JSON.stringify(before?.[name]);
    const next = JSON.stringify(proposed?.[name]);
    return previous === next ? [] : [{ field, previous, next }];
  });

  return (
    <>
      <Button size="small" onClick={() => setOpen(true)}>{t("chat.capabilities.openTemplateDraft")}</Button>
      <Modal
        open={open}
        title={t("chat.capabilities.templateDraftTitle")}
        onCancel={() => setOpen(false)}
        destroyOnHidden
        footer={draft && !draft.published ? (
          <Button type="primary" loading={approve.isPending} onClick={() => approve.mutate()}>
            {t("chat.capabilities.approveTemplateDraft")}
          </Button>
        ) : null}
      >
        {query.isFetching ? <Spin /> : query.isError ? (
          <Alert type="error" showIcon message={query.error.message} />
        ) : draft ? (
          <>
            <Typography.Title level={5}>{proposed?.name}</Typography.Title>
            <Descriptions size="small" column={1} items={changed.map(({ field, previous, next }) => ({
              key: field,
              label: field,
              children: (
                <div style={{ overflowWrap: "anywhere" }}>
                  {before && <div>{t("chat.capabilities.templateDraftBefore")} {previous ?? "—"}</div>}
                  <div>{t("chat.capabilities.templateDraftAfter")} {next ?? "—"}</div>
                </div>
              ),
            }))} />
            {draft.published ? <Alert type="success" showIcon message={t("chat.capabilities.templateDraftPublished")} /> : null}
            {approve.error ? <Alert type="error" showIcon message={approve.error.message} /> : null}
          </>
        ) : null}
      </Modal>
    </>
  );
}
