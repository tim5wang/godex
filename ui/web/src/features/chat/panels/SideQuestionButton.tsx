import { useState } from "react";
import { Badge, Button, Drawer, Tooltip } from "antd";
import { CommentOutlined } from "@ant-design/icons";
import { useI18n } from "../../../i18n";
import { entriesForSession, useSideQuestionStore } from "../sideQuestionStore";
import { SideQuestionPanel } from "./SideQuestionPanel";

/**
 * The entry to side questions (/btw), next to the composer.
 *
 * Asking is an input action, so it sits where input happens. It used to be the ninth tab of
 * the Status inspector, behind the tab bar's overflow menu, where a state viewer was the last
 * place anyone looked for a way to ask something.
 */
export function SideQuestionButton({ sessionId, token }: { sessionId: string; token: string | null }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const count = entriesForSession(useSideQuestionStore((state) => state.entries), sessionId).length;
  const title = t("chat.sideQuestionTitle", undefined, "侧问");
  return (
    <>
      <Tooltip title={title}>
        <Badge count={count} size="small" offset={[-2, 2]}>
          <Button type="text" size="small" icon={<CommentOutlined />} aria-label={title} data-testid="side-question-open" disabled={!sessionId} onClick={() => setOpen(true)} />
        </Badge>
      </Tooltip>
      <Drawer title={title} placement="right" width={420} open={open} onClose={() => setOpen(false)} destroyOnHidden>
        <SideQuestionPanel sessionId={sessionId} token={token} enabled />
      </Drawer>
    </>
  );
}
