import { useRef } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Card, Space, Tag, Typography } from "antd";
import { useI18n } from "../../i18n";
import { request } from "../../lib/apiClient";
import { workContextQueryKey, workEmployeePath, type WorkEmployeeView } from "../../lib/apiWorkContext";
import { useNodeContextStore } from "../../store/nodeContext";
import { useSettingsStore } from "../../store/settings";
import { useOpenWorkConversation } from "./useWorkDesktopData";

export function WorkEmployee({ contextId, readOnly }: { contextId: string; readOnly: boolean }) {
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const node = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const openConversation = useOpenWorkConversation();
  const requestKey = useRef<string>(null);
  const path = workEmployeePath(contextId);
  const queryKey = workContextQueryKey(token, node, "employee", contextId);
  const { data } = useQuery({
    queryKey, queryFn: () => request<WorkEmployeeView>(path, { method: "GET" }, token || null),
    retry: false,
    refetchInterval: (query) => query.state.data?.employee ? 10_000 : false,
  });
  const action = useMutation({
    mutationFn: (operation: "run" | "enable" | "disable") => {
      if (operation === "run") {
        requestKey.current ??= crypto.randomUUID();
        return request(path + "/runs", { method: "POST", headers: { "Idempotency-Key": requestKey.current } }, token || null);
      }
      return request(path, { method: "PATCH", body: JSON.stringify({ enabled: operation === "enable" }) }, token || null);
    },
    onSuccess: (_, operation) => {
      if (operation === "run") requestKey.current = null;
      void queryClient.invalidateQueries({ queryKey });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, node, "detail", contextId) });
    },
  });
  if (!data?.employee || !Array.isArray(data.runs)) return null;
  const { employee, runs } = data;
  const last = runs[0];
  return (
    <Card size="small" title={employee.name}>
      <Space wrap>
        <Typography.Text>{t("workDesktop.employeeRuns", { count: runs.length, limit: employee.run_budget })}</Typography.Text>
        <Tag>{t(employee.enabled ? "workDesktop.employeeEnabled" : "workDesktop.employeeDisabled")}</Tag>
        <Button size="small" disabled={readOnly || !employee.enabled || runs.length >= employee.run_budget || action.isPending}
          loading={action.isPending && action.variables === "run"} onClick={() => action.mutate("run")}>{t("workDesktop.employeeRunNow")}</Button>
        <Button size="small" autoInsertSpace={false} disabled={readOnly || action.isPending} loading={action.isPending && action.variables !== "run"}
          onClick={() => action.mutate(employee.enabled ? "disable" : "enable")}>
          {t(employee.enabled ? "workDesktop.employeeDisable" : "workDesktop.employeeEnable")}
        </Button>
        {last?.execution?.session_id ? (
          <Button size="small" onClick={() => void openConversation(last.execution!.session_id)}>
            {t("workDesktop.openExecution")}
          </Button>
        ) : null}
        {last ? <Tag>{t(`workDesktop.employeeStatuses.${last.status}`)}</Tag> : null}
      </Space>
      {action.error ? <Alert type="error" message={action.error.message} /> : null}
    </Card>
  );
}
