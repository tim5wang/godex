import { App as AntApp } from "antd";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useI18n } from "../../i18n";
import { openSession } from "../../lib/api";
import { submitMessage } from "../../lib/apiAgent";
import { saveWorkArchitectureProgress, workContextQueryKey, type WorkContextDetail, type WorkProgressUpdate } from "../../lib/apiWorkContext";
import { useNodeContextStore } from "../../store/nodeContext";
import { useSettingsStore } from "../../store/settings";
import { useOpenWorkConversation } from "./useWorkDesktopData";

/**
 * The two things a person does to a blueprint without editing its structure:
 *
 *   mark — set a box's state by hand. The saved document comes back with the overlay, so
 *          it is written straight into the cached detail and the map repaints without a
 *          refetch round trip.
 *   ask  — hand the drawing (or the state sweep) to the desktop's main conversation, then
 *          go there. The agent is the one that can read the project; the button only saves
 *          the user from typing the request, and lands them where the work happens.
 */
export function useBlueprintActions(contextId: string | undefined, mainSessionId: string | undefined) {
  const { t } = useI18n();
  const { message } = AntApp.useApp();
  // The detail cache is keyed by the token exactly as the data hook reads it.
  const storedToken = useSettingsStore((state) => state.token);
  const token = storedToken || null;
  const nodeID = useNodeContextStore((state) => state.nodeID);
  const queryClient = useQueryClient();
  const openConversation = useOpenWorkConversation();

  const mark = useMutation({
    mutationFn: (updates: WorkProgressUpdate[]) => saveWorkArchitectureProgress(token, contextId!, updates),
    onSuccess: (architecture) => {
      queryClient.setQueryData<WorkContextDetail>(workContextQueryKey(storedToken, nodeID, "detail", contextId), (current) => current && { ...current, architecture });
    },
    onError: (error) => void message.error(error instanceof Error ? error.message : t("workDesktop.saveFailed")),
  });

  const ask = useMutation({
    mutationFn: async (kind: "draw" | "sync") => {
      if (!mainSessionId) throw new Error(t("workDesktop.blueprintNeedsMain"));
      const text = t(kind === "draw" ? "workDesktop.blueprintDrawPrompt" : "workDesktop.blueprintSyncPrompt");
      await openConversation(mainSessionId, async (target) => {
        const opened = await openSession(token, target.locator);
        if (opened.session_id !== mainSessionId) throw new Error(t("workDesktop.sessionMissing"));
        await submitMessage(token, mainSessionId, { source: "web", sender: "user", text }, { queueMode: "follow_up" });
        void queryClient.invalidateQueries({ queryKey: ["snapshot", token, mainSessionId] });
        void queryClient.invalidateQueries({ queryKey: ["timeline", token, mainSessionId] });
      });
    },
    onSuccess: () => void message.success(t("workDesktop.blueprintAsked")),
    onError: (error) => void message.error(error instanceof Error ? error.message : String(error)),
  });

  return { mark, ask };
}
