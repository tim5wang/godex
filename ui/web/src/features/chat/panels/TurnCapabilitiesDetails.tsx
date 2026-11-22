import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Descriptions, Popconfirm, Space, Tag, Typography } from "antd";
import { useI18n } from "../../../i18n";
import { revokeSessionTurnCapabilities } from "../../../lib/apiAgent";
import type { Snapshot, TurnCapabilities } from "../../../lib/types";
import { applyTurnCapabilities } from "../turnCapabilities";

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
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const localized = (group: string, value: string) => {
    const key = `chat.capabilities.${group}.${value}`;
    const label = t(key);
    return label === key ? value : label;
  };
  const revoking = useMutation({
    mutationFn: () => revokeSessionTurnCapabilities(token, sessionId, turnId),
    onSuccess: (revoked) => {
      queryClient.setQueryData<Snapshot>(["snapshot", token, sessionId], (current) => {
        if (current?.turns?.find((turn) => turn.id === turnId)?.capabilities?.state === "revoked") return current;
        return applyTurnCapabilities(current, turnId, revoked);
      });
    },
  });
  const canRevoke = sessionId && capabilities.state !== "revoked" &&
    ["running", "pending_approval", "interrupted"].includes(turnStatus);
  const actionLabels = (actions?: string[]) => actions?.map((action) => localized("actions", action)).join(", ") || "—";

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
          { key: "resource", label: t("chat.capabilities.resource"), children: capabilities.resource },
          { key: "authorization", label: t("chat.capabilities.authorization"), children: localized("sources", capabilities.authorization) },
          { key: "policy", label: t("chat.capabilities.policy"), children: capabilities.policy_version },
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
                  </Space>
                  {receipt.ref ? (
                    <div>
                      <Typography.Text type="secondary">{t("chat.capabilities.reference")}{" "}</Typography.Text>
                      <Typography.Text code copyable>{receipt.ref}</Typography.Text>
                    </div>
                  ) : null}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {canRevoke ? (
          <Popconfirm
            title={t("chat.capabilities.revokeConfirm")}
            description={t("chat.capabilities.revokeHint")}
            okText={t("chat.capabilities.revoke")}
            onConfirm={() => revoking.mutateAsync().catch(() => undefined)}
          >
            <Button size="small" danger loading={revoking.isPending}>{t("chat.capabilities.revoke")}</Button>
          </Popconfirm>
        ) : null}
        {revoking.isError ? <Alert type="error" showIcon message={revoking.error.message} /> : null}
      </Space>
    </details>
  );
}
