import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Descriptions, Popconfirm, Space, Tag, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { revokeSessionTurnCapabilities } from "../../../lib/apiAgent";
import type { Snapshot, TurnCapabilities } from "../../../lib/types";
import { applyTurnCapabilities } from "../turnCapabilities";
import { ArchitectureDeliveryButton } from "./ArchitectureDeliveryButton";
import { DesktopDraftDeliveryButton } from "./DesktopDraftDeliveryButton";
import { FlowRunDeliveryButton } from "./FlowRunDeliveryButton";
import { TemplateDraftDeliveryButton } from "./TemplateDraftDeliveryButton";

export function TurnCapabilitiesDetails({
  sessionId,
  token,
  turnId,
  turnStatus,
  capabilities,
}: {
  sessionId: string;
  token: string | null;
  turnId: string;
  turnStatus: string;
  capabilities: TurnCapabilities;
}) {
  const queryClient = useQueryClient();
  const revoking = useMutation({
    mutationFn: (action?: string) => revokeSessionTurnCapabilities(token, sessionId, turnId, action),
    onSuccess: (revoked) => {
      queryClient.setQueryData<Snapshot>(["snapshot", token, sessionId], (current) => applyTurnCapabilities(current, turnId, revoked));
    },
  });
  const canRevoke = sessionId && capabilities.state !== "revoked" &&
    ["running", "pending_approval", "interrupted"].includes(turnStatus);
  return (
    <TaskCapabilitiesDetails
      capabilities={capabilities}
      token={token}
      flowDelivery={(id) => <FlowRunDeliveryButton token={token} sessionId={sessionId} turnId={turnId} runId={id} />}
      onRevokeAction={canRevoke ? (action) => revoking.mutateAsync(action) : undefined}
      onRevokeAll={canRevoke ? () => revoking.mutateAsync(undefined) : undefined}
      pending={revoking.isPending}
      error={revoking.error?.message}
    />
  );
}

export function TaskCapabilitiesDetails({
  capabilities,
  token,
  flowDelivery,
  onRevokeAction,
  onRevokeAll,
  pending,
  error,
}: {
  capabilities: TurnCapabilities;
  token: string | null;
  flowDelivery?: (runId: string) => React.ReactNode;
  onRevokeAction?: (action: string) => Promise<unknown>;
  onRevokeAll?: () => Promise<unknown>;
  pending: boolean;
  error?: string;
}) {
  const { t } = useI18n();
  const localized = (group: string, value: string) => {
    const key = `chat.capabilities.${group}.${value}`;
    const label = t(key);
    return label === key ? value : label;
  };
  const actionLabels = (actions?: string[]) => actions?.map((action) => localized("actions", action)).join(", ") || "—";
  const approvalWait = capabilities.last_approval_wait;
  const revocableActions = (capabilities.allowed ?? capabilities.selected ?? []).filter(
    (action) => !capabilities.revoked_actions?.includes(action),
  );

  return (
    <details className="turn-capabilities">
      <summary>
        <span>{t("chat.capabilities.title")}</span>
        <span className="turn-capabilities-overview">
          {t("chat.capabilities.calls", { used: capabilities.calls_started, limit: capabilities.call_limit })}
          {" · "}{localized("states", capabilities.state)}
        </span>
      </summary>
      <Space direction="vertical" size={8} className="turn-capabilities-body">
        <Descriptions size="small" column={1} items={[
          { key: "selected", label: t("chat.capabilities.selected"), children: actionLabels(capabilities.selected) },
          { key: "active", label: t("chat.capabilities.active"), children: actionLabels(capabilities.active) },
          ...(capabilities.revoked_actions?.length ? [{
            key: "revoked", label: t("chat.capabilities.revokedActions"), children: actionLabels(capabilities.revoked_actions),
          }] : []),
          ...Object.entries(capabilities.action_holds ?? {}).map(([action, reason]) => ({
            key: `hold-${action}`,
            label: t("chat.capabilities.onHold", { action: localized("actions", action) }),
            children: localized("holdReasons", reason),
          })),
          { key: "resource", label: t("chat.capabilities.resource"), children: capabilities.resource },
          { key: "authorization", label: t("chat.capabilities.authorization"), children: localized("sources", capabilities.authorization) },
          { key: "policy", label: t("chat.capabilities.policy"), children: capabilities.policy_version },
          ...(approvalWait ? [{
            key: "lastApprovalWait",
            label: t("chat.capabilities.lastApprovalWait"),
            children: [approvalWait.tool, approvalWait.action, approvalWait.request_id].filter(Boolean).join(" · "),
          }] : []),
        ]} />
        {capabilities.receipts?.length ? (
          <div>
            <Typography.Text strong>{t("chat.capabilities.receipts")}</Typography.Text>
            <ul className="turn-capabilities-receipts">
              {capabilities.receipts.map((receipt, index) => (
                <li key={index}>
                  <Space size={4} wrap>
                    {localized("actions", receipt.action)}
                    <Tag color={receipt.status === "unknown" ? "warning" : undefined}>{localized("outcomes", receipt.status)}</Tag>
                    {receipt.call_units ? <Typography.Text type="secondary">
                      {t("chat.capabilities.receiptCost", { count: receipt.call_units })}
                    </Typography.Text> : null}
                  </Space>
                  {receipt.ref ? (
                    <div>
                      <Typography.Text type="secondary">{t("chat.capabilities.reference")}{" "}</Typography.Text>
                      <Typography.Text code copyable>{receipt.ref}</Typography.Text>
                    </div>
                  ) : null}
                  {receipt.delivery?.kind === "flow_run" ? flowDelivery?.(receipt.delivery.id) : null}
                  {receipt.delivery?.kind === "architecture_preview" ? (
                    <ArchitectureDeliveryButton token={token} delivery={receipt.delivery} />
                  ) : null}
                  {receipt.delivery?.kind === "desktop_create_draft" ? (
                    <DesktopDraftDeliveryButton token={token} delivery={receipt.delivery} />
                  ) : null}
                  {receipt.delivery?.kind === "agent_template_draft" ? (
                    <TemplateDraftDeliveryButton token={token} delivery={receipt.delivery} />
                  ) : null}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {onRevokeAll || (onRevokeAction && revocableActions.length) ? (
          <Space wrap>
            {onRevokeAction && revocableActions.map((action) => {
              const label = t("chat.capabilities.revokeAction", { action: localized("actions", action) });
              return (
                <Popconfirm key={action}
                  title={t(onRevokeAll ? "chat.capabilities.revokeActionConfirm" : "chat.capabilities.revokeJobActionConfirm", { action: localized("actions", action) })}
                  okText={t("chat.capabilities.revokeActionSubmit")}
                  onConfirm={() => onRevokeAction(action).catch(() => undefined)}
                >
                  <Button size="small" danger disabled={pending}>{label}</Button>
                </Popconfirm>
              );
            })}
            {onRevokeAll ? <Popconfirm
              title={t("chat.capabilities.revokeConfirm")}
              description={t("chat.capabilities.revokeHint")}
              okText={t("chat.capabilities.revoke")}
              onConfirm={() => onRevokeAll().catch(() => undefined)}
            >
              <Button size="small" danger disabled={pending}>{t("chat.capabilities.revoke")}</Button>
            </Popconfirm> : null}
          </Space>
        ) : null}
        {error ? <Alert type="error" showIcon message={error} /> : null}
      </Space>
    </details>
  );
}
