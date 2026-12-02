import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Card, Input, Modal, Select, Space, Tag, Typography } from "antd";
import { MarkdownContent } from "../../components/MarkdownContent";
import { useI18n } from "../../i18n";
import { APIError, request } from "../../lib/apiClient";
import { openSession } from "../../lib/api";
import { submitMessage } from "../../lib/apiAgent";
import { listTaskboardProjects } from "../../lib/apiProduct";
import {
  workContextQueryKey,
  workEmployeePath,
  type WorkEmployeeDelivery,
  type WorkEmployeeRun,
  type WorkEmployeeView,
} from "../../lib/apiWorkContext";
import { useNodeContextStore } from "../../store/nodeContext";
import { useSettingsStore } from "../../store/settings";
import { useOpenWorkConversation } from "./useWorkDesktopData";

type Dialog = "setup" | "start" | "review" | "learning";

type EmployeeAction =
  | { kind: "setup"; project: string }
  | { kind: "run"; input?: string }
  | { kind: "handoff"; session: string; input: string }
  | { kind: "enabled"; enabled: boolean }
  | { kind: "answer"; run: string; turn: string; answer: string }
  | { kind: "accept"; run: string }
  | { kind: "learning"; run: string; preference: string; procedure: string };

export function WorkEmployee({ contextId, readOnly, mainSessionId }: { contextId: string; readOnly: boolean; mainSessionId?: string }) {
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const node = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const openConversation = useOpenWorkConversation();
  const requestKey = useRef<{ key: string; input?: string }>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [project, setProject] = useState("");
  const [runID, setRunID] = useState("");
  const [runInput, setRunInput] = useState("");
  const [reply, setReply] = useState({ turn: "", text: "" });
  const [preference, setPreference] = useState("");
  const [procedure, setProcedure] = useState("");
  const path = workEmployeePath(contextId);
  const queryKey = workContextQueryKey(token, node, "employee", contextId);
  const { data, error } = useQuery({
    queryKey,
    queryFn: () => request<WorkEmployeeView>(path, { method: "GET" }, token || null),
    retry: false,
    refetchInterval: (query) => {
      const current = query.state.data;
      if (!current?.employee) return false;
      return current.runs.some((run) => ["reserved", "running", "continuing", "checking", "pending_approval"].includes(run.status)) ? 2_500 : 10_000;
    },
  });
  const runs = Array.isArray(data?.runs) ? data.runs : [];
  const selected = runs.find((run) => run.id === runID) ?? runs[0];
  const employee = data?.employee;
  const learning = employee?.delivery_learning;
  const runPath = (id: string) => path + "/runs/" + encodeURIComponent(id);
  const projects = useQuery({
    queryKey: workContextQueryKey(token, node, "employee-projects", contextId),
    queryFn: () => listTaskboardProjects(token || null),
    enabled: dialog === "setup",
  });
  const review = useQuery({
    queryKey: workContextQueryKey(token, node, "employee-delivery", contextId, selected?.id),
    queryFn: () => request<WorkEmployeeDelivery>(runPath(selected.id) + "/delivery", { method: "GET" }, token || null),
    enabled: dialog === "review" && !!selected,
    retry: false,
  });
  const action = useMutation({
    mutationFn: async (operation: EmployeeAction): Promise<WorkEmployeeRun | undefined> => {
      const write = (url: string, method: string, body?: object) =>
        request(url, { method, body: body ? JSON.stringify(body) : undefined }, token || null);
      switch (operation.kind) {
        case "run": {
          if (!requestKey.current || requestKey.current.input !== operation.input) {
            requestKey.current = { key: crypto.randomUUID(), input: operation.input };
          }
          return request<WorkEmployeeRun>(path + "/runs", {
            method: "POST",
            headers: { "Idempotency-Key": requestKey.current.key },
            body: operation.input === undefined ? undefined : JSON.stringify({ input: operation.input }),
          }, token || null);
        }
        case "handoff":
          await openConversation(operation.session, async (target) => {
            const opened = await openSession(token || null, target.locator);
            if (opened.session_id !== operation.session) throw new Error(t("workDesktop.sessionMissing"));
            await submitMessage(token || null, operation.session, { source: "web", sender: "user", text: operation.input }, { queueMode: "follow_up" });
            void queryClient.invalidateQueries({ queryKey: ["snapshot", token, operation.session] });
            void queryClient.invalidateQueries({ queryKey: ["timeline", token, operation.session] });
          });
          break;
        case "setup":
          await write(path, "POST", {
            name: t("workDesktop.employeePilotName"),
            template_id: "release-risk-brief",
            project_id: operation.project,
            task: t("workDesktop.employeePilotTask"),
            acceptance: [1, 2, 3].map((index) => t(`workDesktop.employeePilotCriteria.${index}`)),
            run_budget: 5,
          });
          break;
        case "enabled":
          await write(path, "PATCH", { enabled: operation.enabled });
          break;
        case "answer":
          await write(runPath(operation.run) + "/answer", "POST", { turn_id: operation.turn, answer: operation.answer });
          break;
        case "accept":
          await write(runPath(operation.run) + "/accept", "POST");
          break;
        case "learning":
          await write(runPath(operation.run) + "/learning", "PUT", { preference: operation.preference, procedure: operation.procedure });
          break;
      }
    },
    onSuccess: (run, operation) => {
      if (operation.kind === "handoff") {
        setRunInput("");
      }
      if (operation.kind === "run") {
        requestKey.current = null;
        setRunInput("");
        if (run) {
          setRunID(run.id);
          queryClient.setQueryData<WorkEmployeeView>(queryKey, (prior) =>
            prior && { ...prior, runs: [run, ...prior.runs.filter((item) => item.id !== run.id)] });
        }
      }
      if (operation.kind === "answer") setReply({ turn: "", text: "" });
      if (operation.kind !== "enabled" && operation.kind !== "answer") setDialog(null);
      void queryClient.invalidateQueries({ queryKey });
      void queryClient.invalidateQueries({ queryKey: workContextQueryKey(token, node, "detail", contextId) });
    },
  });

  const noEmployee = error instanceof APIError && error.status === 404;
  if (!employee && (!noEmployee || readOnly)) return null;
  const busy = action.isPending;
  const releaseBrief = employee?.template_id === "release-risk-brief";
  const assignLabel = t(releaseBrief ? "workDesktop.employeeAssignBrief" : "workDesktop.employeeAssign");
  const canRun = !!employee?.enabled && runs.length < employee.run_budget && !readOnly && !busy;
  const chosenProject = project || projects.data?.projects[0]?.id || "";
  const questionTurn = selected?.question_turn_id;
  const answer = questionTurn && reply.turn === questionTurn ? reply.text : "";
  const status = (run: WorkEmployeeRun) => t(`workDesktop.employeeStatuses.${run.status}`);
  function handoffButton(input: string | undefined) {
    if (readOnly || !mainSessionId || !input?.trim()) return null;
    return <Button disabled={busy} onClick={() => action.mutate({ kind: "handoff", session: mainSessionId, input: input.trim() })}>
      {t("workDesktop.employeeHandoff")}
    </Button>;
  }
  function openDialog(next: Dialog) {
    action.reset();
    if (selected && (next === "review" || next === "learning")) setRunID(selected.id);
    if (next === "learning") {
      setPreference(learning?.preference ?? "");
      setProcedure(learning?.procedure ?? "");
    }
    setDialog(next);
  }

  return (
    <Card size="small" title={employee?.name ?? t("workDesktop.employeeTitle")}>
      <Space direction="vertical" size="middle" style={{ width: "100%" }}>
        {!employee ? (
          <Button onClick={() => openDialog("setup")}>{t("workDesktop.employeeSetup")}</Button>
        ) : (
          <>
            <Space wrap>
              <Button type="primary" disabled={!canRun} onClick={() => openDialog("start")}>{assignLabel}</Button>
              {!releaseBrief && (
                <Button disabled={!canRun} onClick={() => action.mutate({ kind: "run" })}>{t("workDesktop.employeeRunNow")}</Button>
              )}
              <Button disabled={readOnly || busy} onClick={() => action.mutate({ kind: "enabled", enabled: !employee.enabled })}>
                {t(employee.enabled ? "workDesktop.employeeDisable" : "workDesktop.employeeEnable")}
              </Button>
              <Tag>{t(employee.enabled ? "workDesktop.employeeEnabled" : "workDesktop.employeeDisabled")}</Tag>
              <Typography.Text type="secondary">{t("workDesktop.employeeRuns", { count: runs.length, limit: employee.run_budget })}</Typography.Text>
            </Space>
            {selected && (
              <Space direction="vertical" size="small" style={{ width: "100%" }}>
                <Space wrap>
                  {runs.length > 1 && (
                    <Select size="small" aria-label={t("workDesktop.employeeSelectRun")} value={selected.id} onChange={(id) => { setRunID(id); action.reset(); }}
                      options={runs.map((run, index) => ({
                        value: run.id,
                        label: t("workDesktop.employeeRunOption", { number: runs.length - index, status: status(run) }),
                      }))} />
                  )}
                  <Tag color={["waiting_input", "waiting_review", "needs_handoff"].includes(selected.status) ? "gold" : selected.status === "accepted" ? "green" : undefined}>
                    {status(selected)}
                  </Tag>
                  {selected.managed && !!selected.step && <Typography.Text type="secondary">
                    {t("workDesktop.employeeStep", { step: selected.step, limit: selected.step_limit ?? 0 })}
                  </Typography.Text>}
                  {selected.execution?.session_id && (
                    <Button size="small" onClick={() => void openConversation(selected.execution!.session_id)}>{t("workDesktop.openExecution")}</Button>
                  )}
                  {(selected.status === "waiting_review" || selected.status === "accepted") && (
                    <Button size="small" type="primary" onClick={() => openDialog("review")}>{t("workDesktop.employeeReview")}</Button>
                  )}
                  {selected.status === "accepted" && !readOnly && (
                    <Button size="small" onClick={() => openDialog("learning")}>{t("workDesktop.employeeLearning")}</Button>
                  )}
                  {selected.status === "waiting_review" && releaseBrief && handoffButton(selected.assignment)}
                </Space>
                {selected.status === "waiting_input" && questionTurn ? (
                  <Alert type="warning" title={selected.detail} description={
                    <Space direction="vertical" style={{ width: "100%" }}>
                      <Input.TextArea aria-label={t("workDesktop.employeeAnswer")} rows={2} maxLength={4000} value={answer}
                        disabled={readOnly || busy} onChange={(event) => setReply({ turn: questionTurn, text: event.target.value })} />
                      <Button size="small" type="primary" disabled={readOnly || !answer.trim() || busy}
                        onClick={() => action.mutate({ kind: "answer", run: selected.id, turn: questionTurn, answer })}>
                        {t("workDesktop.employeeAnswer")}
                      </Button>
                    </Space>
                  } />
                ) : selected.status === "needs_handoff" ? (
                  <Alert type="warning" title={selected.detail} action={handoffButton(selected.assignment)}
                    description={!mainSessionId ? t("workDesktop.employeeHandoffNeedsMain") : undefined} />
                ) : selected.detail && <Typography.Text>{selected.detail}</Typography.Text>}
              </Space>
            )}
          </>
        )}
        {action.error && !dialog && <Alert type="error" title={action.error.message} />}
      </Space>

      <Modal open={dialog === "setup"} title={t("workDesktop.employeeSetup")} onCancel={() => setDialog(null)}
        confirmLoading={busy} okText={t("workDesktop.employeeSetupConfirm")} okButtonProps={{ disabled: !chosenProject }}
        onOk={() => action.mutate({ kind: "setup", project: chosenProject })}>
        <Space direction="vertical" style={{ width: "100%" }}>
          <Typography.Text>{t("workDesktop.employeePilotTask")}</Typography.Text>
          <Select aria-label={t("workDesktop.employeeProject")} placeholder={t("workDesktop.employeeProject")} style={{ width: "100%" }}
            value={chosenProject || undefined} loading={projects.isLoading} onChange={setProject}
            options={projects.data?.projects.map((item) => ({ label: item.name, value: item.id })) ?? []} />
          {(action.error || projects.error) && <Alert type="error" title={(action.error || projects.error)?.message} />}
        </Space>
      </Modal>

      <Modal open={dialog === "start"} title={assignLabel} onCancel={() => setDialog(null)}
        confirmLoading={busy} okText={t(releaseBrief ? "workDesktop.employeeStartBrief" : "workDesktop.employeeStart")}
        onOk={() => action.mutate({ kind: "run", input: runInput.trim() })}
        footer={releaseBrief ? (_, { OkBtn, CancelBtn }) => <Space wrap>{handoffButton(runInput)}<CancelBtn /><OkBtn /></Space> : undefined}>
        <Space direction="vertical" style={{ width: "100%" }}>
          {releaseBrief && <Typography.Text type="secondary">{t("workDesktop.employeeBriefScope")}</Typography.Text>}
          <Input.TextArea aria-label={t("workDesktop.employeeRunInput")} placeholder={t("workDesktop.employeeRunInput")}
            rows={5} maxLength={8000} value={runInput} onChange={(event) => setRunInput(event.target.value)} />
          {action.error && <Alert type="error" title={action.error.message} />}
        </Space>
      </Modal>

      <Modal open={dialog === "review"} title={t("workDesktop.employeeReview")} onCancel={() => setDialog(null)} width={680}
        confirmLoading={busy} okText={t("workDesktop.employeeAccept")} okButtonProps={{ disabled: readOnly || !review.data }}
        footer={selected?.status === "waiting_review" && !readOnly ? undefined : null}
        onOk={() => selected && action.mutate({ kind: "accept", run: selected.id })}>
        {(action.error || review.error) && <Alert type="error" title={(action.error || review.error)?.message} />}
        {review.isFetching && !review.data && <Typography.Text type="secondary">{t("workDesktop.employeeLoadingDelivery")}</Typography.Text>}
        {review.data && (
          <>
            <MarkdownContent content={review.data.delivery.text ?? ""} forceMarkdown />
            <Typography.Text strong>{t("workDesktop.employeeEvidence")}</Typography.Text>
            <ul>
              {review.data.checklist.map((item, index) => (
                <li key={index}>{item.text}{item.evidence ? <div className="wd-muted wd-wrap">{item.evidence}</div> : null}</li>
              ))}
            </ul>
          </>
        )}
      </Modal>

      <Modal open={dialog === "learning"} title={t("workDesktop.employeeLearning")} onCancel={() => setDialog(null)}
        confirmLoading={busy} okText={t("workDesktop.employeeSaveLearning")}
        onOk={() => selected && action.mutate({ kind: "learning", run: selected.id, preference, procedure })}>
        <Space direction="vertical" style={{ width: "100%" }}>
          <label htmlFor="employee-preference">{t("workDesktop.employeePreference")}</label>
          <Input.TextArea id="employee-preference" rows={2} maxLength={4000} value={preference} onChange={(event) => setPreference(event.target.value)} />
          <label htmlFor="employee-procedure">{t("workDesktop.employeeProcedure")}</label>
          <Input.TextArea id="employee-procedure" rows={3} maxLength={4000} value={procedure} onChange={(event) => setProcedure(event.target.value)} />
          {selected?.proposed_procedure && <Alert type="info" title={t("workDesktop.employeeProposedProcedure")}
            description={selected.proposed_procedure}
            action={<Button size="small" onClick={() => setProcedure(selected.proposed_procedure!)}>{t("workDesktop.employeeUseProcedure")}</Button>} />}
          {action.error && <Alert type="error" title={action.error.message} />}
        </Space>
      </Modal>
    </Card>
  );
}
