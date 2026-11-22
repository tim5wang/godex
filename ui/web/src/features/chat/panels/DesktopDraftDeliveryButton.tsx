import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Descriptions, Modal, Spin } from "antd";
import { useI18n } from "../../../i18n";
import { confirmDesktopDraft, getDesktopDraft, workContextQueryKey, type DesktopDraft } from "../../../lib/apiWorkContext";
import type { DeliveryRef } from "../../../lib/typesAgent";
import { useNodeContextStore } from "../../../store/nodeContext";

export function DesktopDraftDeliveryButton({ token, delivery }: { token: string | null; delivery: DeliveryRef }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const nodeId = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const key = workContextQueryKey(token, nodeId, "desktop-draft", delivery.id);
  const query = useQuery({
    queryKey: key,
    queryFn: () => getDesktopDraft(token, delivery.id),
    enabled: open,
    retry: false,
  });
  const confirm = useMutation({
    mutationFn: () => confirmDesktopDraft(token, delivery.id),
    onSuccess: (result) => {
      queryClient.setQueryData<DesktopDraft>(key, (draft) => draft && { ...draft, result });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, nodeId, "contexts") });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, nodeId, "session-index") });
    },
  });
  const draft = query.data;
  const showDraft = draft && !query.isFetching && !query.isError;

  return (
    <>
      <Button size="small" onClick={() => setOpen(true)}>{t("chat.capabilities.openDesktopDraft")}</Button>
      <Modal
        open={open}
        title={t("chat.capabilities.desktopDraftTitle")}
        onCancel={() => setOpen(false)}
        destroyOnHidden
        footer={showDraft && !draft.result ? (
          <Button type="primary" loading={confirm.isPending} onClick={() => confirm.mutate()}>
            {t("chat.capabilities.confirmDesktopDraft")}
          </Button>
        ) : null}
      >
        {query.isFetching ? <Spin /> : query.isError ? (
          <Alert type="error" showIcon message={query.error.message} />
        ) : showDraft ? (
          <>
            <Descriptions size="small" column={1} items={[
              { key: "title", label: t("chat.capabilities.desktopDraftName"), children: draft.input.title },
              { key: "goal", label: t("chat.capabilities.desktopDraftGoal"), children: draft.input.goal },
              ...(draft.input.background ? [{
                key: "background", label: t("chat.capabilities.desktopDraftBackground"), children: draft.input.background,
              }] : []),
            ]} />
            <Alert
              type={draft.result ? "success" : "info"}
              showIcon
              message={t(draft.result
                ? (draft.result.link ? "chat.capabilities.desktopCreatedAndLinked" : "chat.capabilities.desktopCreated")
                : (draft.input.bind_session ? "chat.capabilities.desktopDraftWillLink" : "chat.capabilities.desktopDraftWillCreate"))}
            />
            {confirm.error ? <Alert type="error" showIcon message={confirm.error.message} /> : null}
          </>
        ) : null}
      </Modal>
    </>
  );
}
