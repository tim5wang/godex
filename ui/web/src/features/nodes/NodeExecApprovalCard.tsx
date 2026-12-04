import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, App, Card, Radio, Space, Typography } from "antd";
import { useI18n } from "../../i18n";
import { setNodeExecApproval, type NodeExecApproval } from "../../lib/apiAdmin";
import { getAuthProfile } from "../../lib/apiAuth";
import type { ControlNode } from "../../lib/types";

/** NodeExecApprovalCard is the node OWNER's remote-execution policy control.
 *
 *  `node_exec` used to be governed by the global interactive approval mode, which
 *  meant `interactive_approval_mode: yolo` silently auto-approved shell commands
 *  on remote machines. This card moves that decision to the one place it belongs:
 *  the owner of the machine being executed on.
 *
 *  Shaped after NodeVisibilityCard, with two deliberate differences:
 *
 *   1. There is NO operator exemption on the server. Visibility is estate
 *      administration; "commands may run on my machine without asking me" is a
 *      risk the owner accepts for their own hardware, so a platform admin cannot
 *      set it. The control is hidden — not shown-then-refused — for anyone who is
 *      not the owner, because a switch that always errors teaches the wrong model
 *      of who decides.
 *   2. The three options each carry their own consequence text rather than one
 *      shared hint: "trusted" removes a human from the loop, and that must be
 *      stated where the choice is made, not in a footnote.
 *
 *  The stored value is not the whole story: sandboxed / strict / dev-repair
 *  security profiles ignore "trusted" entirely, which the hint on that option
 *  says outright so nobody is surprised by a policy that looks set but is not in
 *  force.
 */
export function NodeExecApprovalCard({ node, token }: { node?: ControlNode; token: string | null }) {
  const { t } = useI18n();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  // Same query key as App's profile lookup, so this shares the cached answer
  // instead of adding a second request on every node page.
  const profileQuery = useQuery({
    queryKey: ["auth-profile", token],
    queryFn: () => getAuthProfile(token),
    retry: false,
  });
  const [pending, setPending] = useState<NodeExecApproval | null>(null);

  const principal = profileQuery.data?.principal;
  const owner = node?.owner_user_id ?? "";
  const isOwner = owner !== "" && owner === (principal?.user_id ?? "");

  const mutation = useMutation({
    mutationFn: (execApproval: NodeExecApproval) => setNodeExecApproval(token, node?.id ?? "", execApproval),
    onSuccess: async () => {
      setPending(null);
      void message.success(t("nodes.execApprovalUpdateSuccess"));
      await queryClient.invalidateQueries({ queryKey: ["node-overview", node?.id] });
      await queryClient.invalidateQueries({ queryKey: ["control-nodes", token] });
    },
    onError: (err) => {
      setPending(null);
      void message.error(err instanceof Error ? err.message : t("nodes.execApprovalUpdateFailed"));
    },
  });

  if (!node) {
    return null;
  }
  if (!isOwner) {
    return (
      <Card title={t("nodes.execApproval")} size="small">
        <Alert
          type="info"
          showIcon
          message={t("nodes.execApprovalOwnerOnly")}
          description={t("nodes.execApprovalOwnerNote")}
        />
      </Card>
    );
  }

  const current = (node.exec_approval ?? "approve") as NodeExecApproval;
  const value = pending ?? current;
  const note =
    value === "trusted"
      ? t("nodes.execApprovalTrustedNote")
      : value === "review"
        ? t("nodes.execApprovalReviewNote")
        : t("nodes.execApprovalApproveNote");

  return (
    <Card title={t("nodes.execApproval")} size="small" loading={profileQuery.isLoading}>
      <Space direction="vertical" size={8} style={{ width: "100%" }}>
        <Radio.Group
          value={value}
          disabled={mutation.isPending}
          onChange={(event) => {
            const next = event.target.value as NodeExecApproval;
            setPending(next);
            mutation.mutate(next);
          }}
          optionType="button"
          buttonStyle="solid"
        >
          <Radio.Button value="approve">{t("nodes.execApprovalApprove")}</Radio.Button>
          <Radio.Button value="review">{t("nodes.execApprovalReview")}</Radio.Button>
          <Radio.Button value="trusted">{t("nodes.execApprovalTrusted")}</Radio.Button>
        </Radio.Group>
        {/* The consequence of the CURRENT selection, so the risk of "trusted" is
            visible where it is chosen rather than buried in a general hint. */}
        <Alert type={value === "trusted" ? "warning" : "info"} showIcon message={note} />
        <Typography.Text type="secondary">{t("nodes.execApprovalHint")}</Typography.Text>
      </Space>
    </Card>
  );
}
