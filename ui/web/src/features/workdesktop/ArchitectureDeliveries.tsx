import { useQuery } from "@tanstack/react-query";
import { Space, Typography } from "antd";
import { useI18n } from "../../i18n";
import { listWorkArchitectureDeliveries, workContextQueryKey } from "../../lib/apiWorkContext";
import { useNodeContextStore } from "../../store/nodeContext";
import { useSettingsStore } from "../../store/settings";
import { ArchitectureDeliveryButton } from "../chat/panels/ArchitectureDeliveryButton";

export function ArchitectureDeliveries({ contextId }: { contextId: string }) {
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const node = useNodeContextStore((state) => state.nodeID);
  const { data } = useQuery({
    queryKey: workContextQueryKey(token, node, "architecture-deliveries", contextId),
    queryFn: () => listWorkArchitectureDeliveries(token || null, contextId),
    refetchInterval: 15_000,
    retry: false,
  });
  if (!Array.isArray(data) || !data.length) return null;
  return (
    <Space direction="vertical">
      {data.map((card) => (
        <Space key={card.evidence.id} wrap>
          <Typography.Text>{card.schema_version === 1 && card.component === "form"
            ? `${t("chat.capabilities.draftTitle")} · ${t(`chat.capabilities.draftStatuses.${card.status}`)}`
            : card.summary}</Typography.Text>
          {card.evidence.kind === "architecture_preview" && card.evidence.resource_id === contextId
            ? <ArchitectureDeliveryButton token={token || null} delivery={card.evidence} /> : null}
        </Space>
      ))}
    </Space>
  );
}
