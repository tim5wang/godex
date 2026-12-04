import { useEffect, useState } from "react";
import { Input, Modal, Typography } from "antd";
import { validateNewEntry, type NewEntryKind, type NewEntryRefusal } from "./newEntry";
import type { TranslateFn } from "../../i18n";

/** One pending "create a file / folder here" request. `parentDir` is the directory the
 *  action applies to ("." is the workspace root). */
export type NewEntryRequest = { kind: NewEntryKind; parentDir: string };

export type NewEntryModalProps = {
  /** Null closes the dialog. A new object identity re-opens it as a fresh dialog. */
  request: NewEntryRequest | null;
  /** Performs the create. Rejecting keeps the dialog open and shows the error, so a failed
   *  create can never look like a success. */
  create: (kind: NewEntryKind, path: string) => Promise<void>;
  /** Called after `create` resolves; the caller refreshes the tree and selects the entry. */
  onCreated: (path: string, kind: NewEntryKind) => void;
  onCancel: () => void;
  t: TranslateFn;
};

/** NewEntryModal replaces `window.prompt` for creating files and folders.
 *
 *  window.prompt had three problems beyond looking like a 1998 browser: it cannot validate
 *  before the API call, it cannot show a per-field error, and it cannot indicate that the
 *  request is in flight — so a slow relay node left the user with no feedback and a second
 *  click created a duplicate. This dialog owns the name, the validation, the pending state
 *  and the error, and both Files surfaces share it (they had two different dialogs before,
 *  one English-only). */
export function NewEntryModal({ request, create, onCreated, onCancel, t }: NewEntryModalProps) {
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  const [submitting, setSubmitting] = useState(false);

  // A new request is a fresh dialog: keeping the previous name or error would make the
  // second "new file" open with the first one's text and red border.
  useEffect(() => {
    setName("");
    setError("");
    setSubmitting(false);
  }, [request]);

  const kind = request?.kind ?? "file";
  const parentDir = request?.parentDir ?? ".";
  const title = kind === "file" ? t("files.newFile") : t("files.newFolder");
  const placeholder = kind === "file" ? t("files.createFilePrompt") : t("files.createDirPrompt");

  const refusalText = (reason: NewEntryRefusal): string => {
    switch (reason) {
      case "empty":
        return t("files.newEntryEmpty");
      case "separator":
        return t("files.newEntrySeparator");
      case "parentRef":
        return t("files.newEntryParentRef");
      case "reserved":
        return t("files.newEntryReserved");
    }
  };

  const submit = async () => {
    if (!request || submitting) return;
    const result = validateNewEntry(kind, parentDir, name);
    if (!result.ok) {
      setError(refusalText(result.reason));
      return;
    }
    setError("");
    setSubmitting(true);
    try {
      await create(kind, result.path);
      onCreated(result.path, kind);
    } catch (e) {
      // An empty rejection message would render as a blank dialog with a red border, which
      // reads as "nothing happened"; fall back to a stated failure instead.
      const detail = e instanceof Error ? e.message.trim() : "";
      setError(detail || t("files.createFailed"));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      open={!!request}
      title={title}
      okText={t("files.create")}
      cancelText={t("files.cancel")}
      confirmLoading={submitting}
      onOk={() => { void submit(); }}
      onCancel={onCancel}
      destroyOnHidden
    >
      <Typography.Paragraph type="secondary" style={{ marginBottom: 8, fontSize: 12 }}>
        {parentDir === "." ? t("files.workspaceRoot") : parentDir}
      </Typography.Paragraph>
      <Input
        autoFocus
        value={name}
        placeholder={placeholder}
        aria-label={placeholder}
        status={error ? "error" : undefined}
        disabled={submitting}
        onChange={(e) => { setName(e.target.value); if (error) setError(""); }}
        onPressEnter={() => { void submit(); }}
        data-testid="files-new-entry-name"
      />
      {error ? (
        <Typography.Text type="danger" style={{ display: "block", marginTop: 8 }} data-testid="files-new-entry-error">
          {error}
        </Typography.Text>
      ) : null}
    </Modal>
  );
}
