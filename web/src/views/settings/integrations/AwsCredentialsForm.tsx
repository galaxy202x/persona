// The fields of Cloud Hosts' AWS credentials in its secret's dialog (ExtensionConfiguration.tsx SecretDialog): an access
// key's two values, or the text of a credentials file for several accounts and session tokens. Read before it is sent
// (awsCredentials.ts).
import { useEffect, useId, useRef, useState } from "react";
import { t } from "../../../i18n";
import { cx, IconButton, SECRET_INPUT } from "../../../ui/atoms";
import { placeAwsPaste, type AwsDraft, type AwsDraftField, type AwsField, type AwsProblem } from "./awsCredentials";

// password managers: none of them should offer to save a key as the hub's password
const QUIET = { ...SECRET_INPUT, autoCapitalize: "off", autoCorrect: "off" } as const;

/** What is wrong, in words: fixed text, with an account's or a line's number at most, never what was typed. */
export function awsProblemText(p: AwsProblem): string {
  switch (p.code) {
    case "none": return t("settings-extensions.aws_none");
    case "missing_id": return t("settings-extensions.aws_missing_id");
    case "missing_secret": return t("settings-extensions.aws_missing_secret");
    case "id_format": return t("settings-extensions.aws_id_format");
    case "secret_format": return t("settings-extensions.aws_secret_format");
    case "multiple": return t("settings-extensions.aws_multiple", { ini: t("settings-extensions.aws_use_ini") });
    case "session": return t("settings-extensions.aws_session", { ini: t("settings-extensions.aws_use_ini") });
    case "extra": return t("settings-extensions.aws_extra");
    case "id_in_secret": return t("settings-extensions.aws_id_in_secret");
    case "secret_in_id": return t("settings-extensions.aws_secret_in_id");
    case "ini_none": return t("settings-extensions.aws_ini_none");
    case "ini_line": return t("settings-extensions.aws_ini_line", { line: p.line, fields: t("settings-extensions.aws_use_fields") });
    case "ini_missing_id": return t("settings-extensions.aws_ini_missing_id", { account: p.account });
    case "ini_missing_secret": return t("settings-extensions.aws_ini_missing_secret", { account: p.account });
    case "ini_missing_both": return t("settings-extensions.aws_ini_missing_both", { account: p.account });
    case "ini_missing_token": return t("settings-extensions.aws_ini_missing_token", { account: p.account });
    case "ini_quotes": return t("settings-extensions.aws_ini_quotes", { account: p.account });
    case "ini_id_format": return t("settings-extensions.aws_ini_id_format", { account: p.account });
    case "ini_secret_format": return t("settings-extensions.aws_ini_secret_format", { account: p.account });
    case "ini_token_format": return t("settings-extensions.aws_ini_token_format", { account: p.account });
    case "ini_name": return t("settings-extensions.aws_ini_name", { account: p.account });
    case "ini_duplicate": return t("settings-extensions.aws_ini_duplicate", { account: p.account });
  }
}

/** What an edit put in at once: `next` without what it shares with `prev` at either end. */
function insertedText(prev: string, next: string): string {
  let start = 0;
  while (start < prev.length && start < next.length && prev[start] === next[start]) start++;
  let end = 0;
  while (end < prev.length - start && end < next.length - start && prev[prev.length - 1 - end] === next[next.length - 1 - end]) end++;
  return next.slice(start, next.length - end);
}

/** Either of the two fields takes a whole CSV, credentials file or pair of lines, and fills both. */
export function AwsCredentialsForm({ title, inputClass, draft, onDraft, onProblem, failed, invalid, errorId, replace, disabled }: {
  /** The secret's title: the name of the credentials file's box. */
  title: string;
  /** The dialog's own field style. */
  inputClass: string;
  draft: AwsDraft;
  onDraft: (draft: AwsDraft) => void;
  /** A paste that was not taken. */
  onProblem: (field: AwsField, problem: AwsProblem) => void;
  /** Something is wrong and can be changed now: the focus goes to `invalid`, or to the first field. */
  failed: boolean;
  invalid: AwsDraftField | null;
  errorId?: string;
  /** Credentials are saved already: these replace them. */
  replace: boolean;
  disabled: boolean;
}) {
  const id = useId();
  const [shown, setShown] = useState(false);
  const [split, setSplit] = useState(false);
  const idField = useRef<HTMLInputElement>(null);
  const secretField = useRef<HTMLInputElement>(null);
  const fileField = useRef<HTMLTextAreaElement>(null);
  const first = draft.useFile ? "file" : "id";
  useEffect(() => {
    if (failed) ({ id: idField, secret: secretField, file: fileField })[invalid ?? first].current?.focus();
  }, [failed, invalid, first]);

  /** Whether `text`, put into `field` at once, was more than a plain value and is dealt with. */
  const take = (field: AwsField, text: string): boolean => {
    const placed = placeAwsPaste(field, text);
    if (!placed) return false;
    if ("problem" in placed) {
      setSplit(false);
      onProblem(field, placed.problem);
    } else {
      setSplit(!!placed.fill.id && !!placed.fill.secret);
      onDraft({ ...draft, ...placed.fill });
    }
    return true;
  };
  const toggle = (
    <IconButton
      icon={shown ? "eyeOff" : "eye"}
      label={shown ? t("settings-extensions.secret_hide") : t("settings-extensions.secret_show")}
      onClick={() => setShown((x) => !x)}
      disabled={disabled}
    />
  );
  const placeholder = replace ? t("settings-extensions.secret_replace_placeholder") : undefined;

  if (draft.useFile) {
    return (
      <div className="flex items-start gap-1.5">
        <textarea
          ref={fileField}
          rows={5}
          value={draft.file}
          onChange={(e) => onDraft({ ...draft, file: e.target.value })}
          autoFocus
          autoComplete="off"
          {...QUIET}
          placeholder={placeholder ?? t("settings-extensions.secret_placeholder")}
          aria-label={title}
          aria-invalid={invalid === "file" || undefined}
          aria-describedby={errorId}
          disabled={disabled}
          className={cx(inputClass, "h-auto min-w-0 flex-1 resize-y py-2 font-mono leading-relaxed shadow-inset-field", !shown && "[-webkit-text-security:disc]")}
        />
        {toggle}
      </div>
    );
  }
  const field = (name: AwsField, label: string, hint: string) => (
    <div className="flex min-w-0 flex-col gap-1">
      <label htmlFor={`${id}-${name}`} className="text-label font-medium text-ink-2">{label}</label>
      <div className="flex items-center gap-1.5">
        <input
          id={`${id}-${name}`}
          ref={name === "id" ? idField : secretField}
          type={name === "id" || shown ? "text" : "password"}
          value={draft[name]}
          onChange={(e) => {
            // A drop, or a phone keyboard's own clipboard, puts a whole text in without a paste event.
            const inserted = insertedText(draft[name], e.target.value);
            if (inserted.length > 1 && take(name, inserted)) return;
            setSplit(false);
            onDraft({ ...draft, [name]: e.target.value });
          }}
          onPaste={(e) => {
            if (take(name, e.clipboardData?.getData("text") ?? "")) e.preventDefault();
          }}
          autoFocus={name === "id"}
          autoComplete={name === "id" ? "off" : "new-password"}
          {...QUIET}
          placeholder={hint}
          aria-invalid={invalid === name || undefined}
          aria-describedby={errorId}
          disabled={disabled}
          className={cx(inputClass, "h-9 min-w-0 flex-1 font-mono shadow-inset-field pointer-coarse:h-11")}
        />
        {name === "secret" && toggle}
      </div>
    </div>
  );
  return (
    <div className="flex flex-col gap-3">
      {field("id", t("settings-extensions.aws_id_label"), t("settings-extensions.aws_id_placeholder"))}
      {field("secret", t("settings-extensions.aws_secret_label"), placeholder ?? t("settings-extensions.aws_secret_placeholder"))}
      <p role="status" className="text-label text-ink-2 empty:hidden">{split ? t("settings-extensions.aws_split") : ""}</p>
    </div>
  );
}
