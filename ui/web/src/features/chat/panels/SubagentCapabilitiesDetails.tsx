import { useMutation, useQueryClient } from "@tanstack/react-query";
import { revokeSessionSubagentCapability } from "../../../lib/apiAgent";
import type { DurableSubagentJob } from "../../../lib/types";
import { mergeTaskCapabilities } from "../turnCapabilities";
import { TaskCapabilitiesDetails } from "./TurnCapabilitiesDetails";

export function SubagentCapabilitiesDetails({ job, sessionId, token }: {
  job: DurableSubagentJob;
  sessionId: string;
  token: string | null;
}) {
  const queryClient = useQueryClient();
  const queryKey = ["subagents", token, sessionId];
  const revoking = useMutation({
    mutationFn: (action: string) => revokeSessionSubagentCapability(token, sessionId, job.job_id, action),
    onSuccess: async (result) => {
      const updated = result.task_capabilities;
      if (!updated) return;
      await queryClient.cancelQueries({ queryKey });
      queryClient.setQueryData<DurableSubagentJob[]>(queryKey, (jobs) => jobs?.map((item) => item.job_id === job.job_id
        ? { ...item, task_capabilities: mergeTaskCapabilities(item.task_capabilities, updated) }
        : item));
      void queryClient.invalidateQueries({ queryKey });
    },
  });
  if (!job.task_capabilities) return null;
  return (
    <TaskCapabilitiesDetails
      capabilities={job.task_capabilities}
      token={token}
      onRevokeAction={sessionId ? (action) => revoking.mutateAsync(action) : undefined}
      pending={revoking.isPending}
      error={revoking.error?.message}
    />
  );
}
