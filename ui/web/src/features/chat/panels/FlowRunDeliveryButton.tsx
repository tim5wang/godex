import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, Button, Modal, Spin, Tag, Typography } from "antd";
import { Link } from "react-router-dom";
import { useI18n } from "../../../i18n";
import { request } from "../../../lib/apiClient";
import type { FlowRunView } from "../../../lib/apiFlow";
import { useNodeContextStore } from "../../../store/nodeContext";

export function FlowRunDeliveryButton({ token, sessionId, turnId, runId }: {
  token: string | null; sessionId: string; turnId: string; runId: string;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const node = useNodeContextStore((state) => state.nodeID);
  const path = `/sessions/${encodeURIComponent(sessionId)}/turns/${encodeURIComponent(turnId)}/flow-deliveries/${encodeURIComponent(runId)}`;
  const run = useQuery({
    queryKey: ["turn-flow-delivery", node, token, sessionId, turnId, runId], enabled: open,
    queryFn: () => request<FlowRunView>(path, { method: "GET" }, token),
    refetchInterval: open ? 5_000 : false, retry: false,
  });
  const label = t("chat.capabilities.openFlowRun");
  return (
    <>
      <Button size="small" onClick={() => setOpen(true)}>{label}</Button>
      <Modal open={open} title={label} footer={null} onCancel={() => setOpen(false)}>
        {run.isPending && open ? <Spin /> : null}
        {run.error ? <Alert type="error" message={run.error.message} /> : null}
        {run.data ? (
          <>
            <Typography.Paragraph copyable>{run.data.run_id}</Typography.Paragraph>
            <Tag>{run.data.status}</Tag>
            <Link to="/flows">{run.data.flow_id}</Link>
            {run.data.error ? <Alert type="error" message={run.data.error} /> : null}
            {run.data.outputs ? <pre>{JSON.stringify(run.data.outputs, null, 2)}</pre> : null}
          </>
        ) : null}
      </Modal>
    </>
  );
}
