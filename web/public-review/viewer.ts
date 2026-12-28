import {
  createPublicComment,
  fetchPublicReview,
  ReviewApiError,
  unlockPublicReview,
  updatePublicProfile,
  type CreatePublicCommentInput,
  type PublicReviewPayload,
  type ReviewCommentItem,
  type ReviewDocumentData,
  type ReviewViewerInfo,
} from "./api";

export type ViewerPhase =
  | "loading"
  | "passcode"
  | "ready"
  | "expired"
  | "revoked"
  | "unavailable"
  | "error";

export interface SelectedQuote {
  sectionKey: string;
  text: string;
  prefix?: string;
  suffix?: string;
  start?: number;
  end?: number;
}

/** A form that sends: a paragraph's new comment (`parentId` null), a reply to a comment, or the name popover. */
export type SendForm = { form: "comment"; sectionKey: string; parentId: string | null } | { form: "name" };

/** Whether `at` is the comment form of `sectionKey` and `parentId`. */
export function isCommentForm(at: SendForm | null, sectionKey: string | null, parentId: string | null): boolean {
  return at?.form === "comment" && at.sectionKey === sectionKey && at.parentId === parentId;
}

export interface PendingCommentSubmit {
  sectionKey: string;
  parentId: string | null;
  body: string;
  quote?: SelectedQuote | null;
}

export interface ReviewViewerState {
  phase: ViewerPhase;
  busy: boolean;
  errorCode: string;
  /** The form `errorCode` belongs to after a failed send, and no other form shows it; null for the page's own errors. */
  errorAt: SendForm | null;
  /** Counts failed sends: the page announces a failure once, not on every later draw. */
  errorSeq: number;
  review: ReviewDocumentData | null;
  comments: ReviewCommentItem[];
  viewer: ReviewViewerInfo;
  activeSection: string | null;
  replyToId: string | null;
  selectedQuote: SelectedQuote | null;
  activeHighlightCommentId: string | null;
  draftCommentBody: string;
  draftReplyBody: string;
  nicknamePrompt: { open: boolean; pendingSubmit?: PendingCommentSubmit };
}

/** A random ID; `crypto.randomUUID` is missing on a review opened over plain HTTP. */
function newClientId(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

function buildCommentInput(
  clientId: string,
  sectionKey: string,
  parentId: string | null,
  body: string,
  quote?: SelectedQuote | null,
  displayName?: string,
): CreatePublicCommentInput {
  const input: CreatePublicCommentInput = {
    client_id: clientId,
    section_key: sectionKey,
    parent_id: parentId,
    body,
  };
  if (displayName) {
    input.display_name = displayName;
  }
  if (quote && quote.sectionKey === sectionKey && !parentId) {
    input.quote_text = quote.text;
    if (quote.prefix !== undefined) input.quote_prefix = quote.prefix;
    if (quote.suffix !== undefined) input.quote_suffix = quote.suffix;
    if (quote.start !== undefined) input.quote_start = quote.start;
    if (quote.end !== undefined) input.quote_end = quote.end;
  }
  return input;
}

/** Statuses the hub answers a write with when the link itself no longer lets this reader in: not signed in to it (401),
 *  the passcode or the invite is wanted again (403), gone (404, 410). */
const LINK_STATUSES: ReadonlySet<number> = new Set([401, 403, 404, 410]);

/** Whether a failed write is an answer about the link itself rather than about what was sent. */
function isLinkError(err: unknown): err is ReviewApiError {
  return err instanceof ReviewApiError && (LINK_STATUSES.has(err.status) || err.code === "expired" || err.code === "revoked" || err.code === "not_found");
}

/** The longest comment the hub takes, in characters. */
export const MAX_COMMENT_CHARS = 4000;

/** `errorCode` beside a first comment whose name did not save, so the comment was never sent. */
const NAME_NOT_SAVED = "name_not_saved";

/** Failures with no answer from the hub: the comment may have arrived all the same. */
const UNCONFIRMED: ReadonlySet<string> = new Set(["network_error", "invalid_response"]);

/**
 * What to say beside a form whose send failed, as the name of a text in the `public-review` catalog; "" for nothing.
 * `form` is the form that shows it: a comment or reply, or the name popover. A locked review says so in its own banner.
 */
export function sendErrorText(code: string, form: SendForm["form"]): "" | "name_required" | "name_invalid" | "name_failed" | "rate_limited" | "comment_invalid" | "comment_unconfirmed" | "comment_failed" {
  if (!code || code === "locked") return "";
  if (code === "rate_limited") return "rate_limited";
  if (code === "invalid_display_name") return "name_invalid";
  if (form === "name" || code === NAME_NOT_SAVED) return "name_failed";
  if (code === "display_name_required") return "name_required";
  if (code === "invalid_comment") return "comment_invalid";
  return UNCONFIRMED.has(code) ? "comment_unconfirmed" : "comment_failed";
}

export class ReviewViewerController {
  state: ReviewViewerState = {
    phase: "loading",
    busy: false,
    errorCode: "",
    errorAt: null,
    errorSeq: 0,
    review: null,
    comments: [],
    viewer: { display_name: "", has_name: false },
    activeSection: null,
    replyToId: null,
    selectedQuote: null,
    activeHighlightCommentId: null,
    draftCommentBody: "",
    draftReplyBody: "",
    nicknamePrompt: { open: false },
  };

  constructor(
    private readonly token: string,
    private readonly onChange: (state: ReviewViewerState) => void,
    private readonly inviteToken?: string,
  ) {}

  private emit() {
    this.onChange({ ...this.state });
  }

  async load(): Promise<void> {
    if (!this.token) {
      this.state.phase = "unavailable";
      this.emit();
      return;
    }
    if (this.state.busy) return;
    this.state.busy = true;
    this.clearError();
    this.emit();
    try {
      const payload = await fetchPublicReview(this.token, this.inviteToken);
      this.applyPayload(payload);
    } catch (err) {
      this.applyError(err);
    } finally {
      this.state.busy = false;
      this.emit();
    }
  }

  private applyPayload(payload: PublicReviewPayload) {
    this.state.viewer = payload.viewer ?? { display_name: "", has_name: false };
    if (payload.status === "passcode_required" || !payload.unlocked) {
      this.state.phase = "passcode";
      this.state.review = null;
      this.state.comments = [];
      return;
    }
    this.state.phase = "ready";
    this.state.review = payload.review ?? null;
    this.state.comments = payload.comments ?? [];
  }

  private applyError(err: unknown) {
    if (err instanceof ReviewApiError) {
      if (err.code === "expired") {
        this.state.phase = "expired";
      } else if (err.code === "revoked") {
        this.state.phase = "revoked";
      } else if (err.code === "not_found" || err.status === 404) {
        this.state.phase = "unavailable";
      } else if (err.code === "invalid_passcode" || err.code === "rate_limited") {
        this.state.errorCode = err.code;
      } else {
        this.state.phase = "error";
        this.state.errorCode = err.code;
      }
      return;
    }
    this.state.phase = "error";
    this.state.errorCode = "network_error";
  }

  /** A comment or a name that did not go through: the document and what was written stay, and `errorCode` says why
   *  beside the form that was sent (`at`, sendErrorText). A review its owner locked gets its banner instead. An answer
   *  about the link itself (it expired, was revoked, is gone, or wants its passcode or invite again) still changes the
   *  page, as it does on load. */
  private sendFailed(err: unknown, at: SendForm) {
    if (err instanceof ReviewApiError && err.code === "locked") {
      if (this.state.review) this.state.review = { ...this.state.review, locked: true };
      this.state.errorCode = "locked";
      this.state.errorAt = null;
      return;
    }
    if (isLinkError(err)) {
      this.applyError(err);
      return;
    }
    this.state.errorCode = err instanceof ReviewApiError ? err.code : "network_error";
    this.state.errorAt = at;
    this.state.errorSeq++;
  }

  /** Whether a comment failed behind another form, so its note has not been on screen yet. */
  private failedUnseen(): boolean {
    return this.state.errorAt?.form === "comment" && !isCommentForm(this.state.errorAt, this.state.activeSection, this.state.replyToId);
  }

  /** Opens the form of `sectionKey` and `replyToId`. A failed send's note goes with its own form when that one is left;
   *  a note not seen yet waits for its form, and the name popover keeps its own. */
  private showForm(sectionKey: string | null, replyToId: string | null) {
    const at = this.state.errorAt;
    const unseen = this.failedUnseen();
    this.state.activeSection = sectionKey;
    this.state.replyToId = replyToId;
    if (!at || (at.form === "comment" && !unseen && !isCommentForm(at, sectionKey, replyToId))) this.clearError();
  }

  /** Forgets a failed send's note, when its form goes away or is sent again. */
  private clearError() {
    this.state.errorCode = "";
    this.state.errorAt = null;
  }

  /** The `client_id` of each comment that was sent and not answered with success, by its place, text and quoted passage.
   *  Trying the same comment again sends the same ID, so the hub stores it once. */
  private clientIds = new Map<string, string>();

  private async postComment(sectionKey: string, parentId: string | null, body: string, quote: SelectedQuote | null, displayName?: string): Promise<ReviewCommentItem> {
    const key = JSON.stringify([sectionKey, parentId, body, quote && [quote.text, quote.start, quote.end]]);
    const clientId = this.clientIds.get(key) ?? newClientId();
    this.clientIds.set(key, clientId);
    const { comment, viewer } = await createPublicComment(this.token, buildCommentInput(clientId, sectionKey, parentId, body, quote, displayName), this.inviteToken);
    this.clientIds.delete(key);
    if (!displayName) this.state.viewer = viewer;
    this.state.comments = [...this.state.comments.filter((c) => c.id !== comment.id), comment];
    return comment;
  }

  /** What a comment that went through leaves behind: its own form closed and emptied, its quote shown in the text,
   *  without clobbering a draft, reply target, or quote the reader already moved on to while it was in flight. */
  private commentSent(
    comment: ReviewCommentItem,
    parentId: string | null,
    quote: SelectedQuote | null,
    sentBody: string,
    startedSection: string | null,
    startedReplyTo: string | null,
  ) {
    if (parentId) {
      const sameReplyTarget = this.state.replyToId === startedReplyTo;
      if (this.state.replyToId === parentId) this.state.replyToId = null;
      if (sameReplyTarget && this.state.draftReplyBody.trim() === sentBody) {
        this.state.draftReplyBody = "";
      }
    } else if (this.state.activeSection === startedSection && this.state.draftCommentBody.trim() === sentBody) {
      this.state.draftCommentBody = "";
    }
    if (quote) {
      if (this.state.selectedQuote === quote) this.state.selectedQuote = null;
      if (this.state.activeSection === comment.section_key) {
        this.state.activeHighlightCommentId = comment.id;
      }
    }
  }

  async unlock(passcode: string): Promise<void> {
    if (!passcode || this.state.busy) return;
    this.state.busy = true;
    this.clearError();
    this.emit();
    try {
      await unlockPublicReview(this.token, passcode, this.inviteToken);
      const payload = await fetchPublicReview(this.token, this.inviteToken);
      this.applyPayload(payload);
    } catch (err) {
      this.applyError(err);
    } finally {
      this.state.busy = false;
      this.emit();
    }
  }

  selectSection(sectionKey: string | null) {
    this.showForm(sectionKey, null);
    if (!sectionKey || (this.state.selectedQuote && this.state.selectedQuote.sectionKey !== sectionKey)) {
      this.state.selectedQuote = null;
    }
    if (!sectionKey) {
      this.state.activeHighlightCommentId = null;
    } else if (this.state.activeHighlightCommentId) {
      const active = this.state.comments.find((c) => c.id === this.state.activeHighlightCommentId);
      if (!active || active.section_key !== sectionKey) {
        this.state.activeHighlightCommentId = null;
      }
    }
    this.emit();
  }

  setQuoteSelection(quote: SelectedQuote | null) {
    if (!quote) {
      this.clearQuoteSelection();
      return;
    }
    this.state.selectedQuote = quote;
    this.showForm(quote.sectionKey, null);
    this.state.activeHighlightCommentId = null;
    this.emit();
  }

  clearQuoteSelection() {
    this.state.selectedQuote = null;
    this.emit();
  }

  selectQuoteComment(sectionKey: string, commentId: string) {
    this.showForm(sectionKey, null);
    this.state.activeHighlightCommentId = commentId;
    this.emit();
  }

  setReplyTo(commentId: string | null) {
    this.showForm(this.state.activeSection, commentId);
    if (!commentId) this.state.draftReplyBody = "";
    this.emit();
  }

  setDraftBody(parentId: string | null, value: string) {
    if (parentId) this.state.draftReplyBody = value;
    else this.state.draftCommentBody = value;
  }

  openNicknameModal(pending?: PendingCommentSubmit) {
    this.state.nicknamePrompt = { open: true, pendingSubmit: pending };
    if (this.state.errorAt?.form === "name") this.clearError();
    this.emit();
  }

  closeNicknameModal() {
    if (this.state.busy) return; // the name is on its way, and the comment that waited for it goes with it
    this.state.nicknamePrompt = { open: false };
    if (this.state.errorAt?.form === "name") this.clearError();
    this.emit();
  }

  /** Saves the reviewer's name, then posts the comment that waited for it; true once both are done. */
  async saveNickname(name: string): Promise<boolean> {
    const trimmed = name.trim();
    if (!trimmed || this.state.busy) return false;
    const pending = this.state.nicknamePrompt.pendingSubmit;
    const startedSection = this.state.activeSection;
    const startedReplyTo = this.state.replyToId;
    // a failure is told where the name was typed: in the popover, or beside the first comment
    let at: SendForm = this.state.nicknamePrompt.open || !pending ? { form: "name" } : { form: "comment", sectionKey: pending.sectionKey, parentId: pending.parentId };
    let named = false;
    this.state.busy = true;
    this.clearError();
    this.emit();
    try {
      const { viewer } = await updatePublicProfile(this.token, trimmed, this.inviteToken);
      named = true;
      this.state.viewer = viewer;
      this.state.comments = this.state.comments.map((c) => (c.is_mine ? { ...c, author_name: viewer.display_name } : c));
      this.state.nicknamePrompt = { open: false };
      if (pending) {
        at = { form: "comment", sectionKey: pending.sectionKey, parentId: pending.parentId };
        const comment = await this.postComment(pending.sectionKey, pending.parentId, pending.body, pending.quote ?? null, viewer.display_name);
        this.commentSent(comment, pending.parentId, pending.quote ?? null, pending.body, startedSection, startedReplyTo);
      }
      return true;
    } catch (err) {
      this.sendFailed(err, at);
      // beside a first comment, a name that did not save is the name's failure: the comment was not sent at all
      if (!named && this.state.errorAt?.form === "comment" && this.state.errorCode !== "rate_limited" && this.state.errorCode !== "invalid_display_name") {
        this.state.errorCode = NAME_NOT_SAVED;
      }
      return false;
    } finally {
      this.state.busy = false;
      this.emit();
    }
  }

  /** `displayName`: the name typed beside the first comment, saved before the comment goes (the same two calls as the
   *  name prompt); without it a reviewer with no name gets the prompt, the comment kept for after. */
  async submitComment(sectionKey: string, body: string, parentId: string | null, displayName?: string): Promise<boolean> {
    const trimmed = body.trim();
    if (!trimmed || this.state.busy || this.state.review?.locked) return false;
    const quote = !parentId && this.state.selectedQuote?.sectionKey === sectionKey ? this.state.selectedQuote : null;
    if (!this.state.viewer.has_name) {
      const pending = { sectionKey, parentId, body: trimmed, quote };
      if (displayName?.trim()) {
        this.state.nicknamePrompt = { open: false, pendingSubmit: pending };
        return this.saveNickname(displayName);
      }
      this.openNicknameModal(pending);
      return false;
    }
    const startedSection = this.state.activeSection;
    const startedReplyTo = this.state.replyToId;
    this.state.busy = true;
    // sending from one form leaves another's unseen note in place
    if (!this.failedUnseen() || isCommentForm(this.state.errorAt, sectionKey, parentId)) this.clearError();
    this.emit();
    try {
      const comment = await this.postComment(sectionKey, parentId, trimmed, quote);
      this.commentSent(comment, parentId, quote, trimmed, startedSection, startedReplyTo);
      return true;
    } catch (err) {
      if (err instanceof ReviewApiError && err.code === "display_name_required") {
        this.openNicknameModal({ sectionKey, parentId, body: trimmed, quote });
      } else {
        this.sendFailed(err, { form: "comment", sectionKey, parentId });
      }
      return false;
    } finally {
      this.state.busy = false;
      this.emit();
    }
  }
}

export interface CommentThreadNode {
  comment: ReviewCommentItem;
  replies: ReviewCommentItem[];
}

/** Groups comments for a given section into chronological top-level threads + replies. */
export function threadsForSection(comments: ReviewCommentItem[], sectionKey: string): CommentThreadNode[] {
  const bySection = comments.filter((c) => c.section_key === sectionKey);
  const byId = new Map<string, ReviewCommentItem>();
  for (const c of bySection) byId.set(c.id, c);

  const rootOf = (c: ReviewCommentItem): string => {
    let cur: ReviewCommentItem | undefined = c;
    const seen = new Set<string>();
    while (cur?.parent_id && byId.has(cur.parent_id) && !seen.has(cur.id)) {
      seen.add(cur.id);
      cur = byId.get(cur.parent_id);
    }
    return cur?.id ?? c.id;
  };

  const roots: CommentThreadNode[] = [];
  const rootMap = new Map<string, CommentThreadNode>();
  for (const c of bySection) {
    if (!c.parent_id || !byId.has(c.parent_id)) {
      const node: CommentThreadNode = { comment: c, replies: [] };
      roots.push(node);
      rootMap.set(c.id, node);
    }
  }
  for (const c of bySection) {
    if (c.parent_id && byId.has(c.parent_id)) {
      const rId = rootOf(c);
      rootMap.get(rId)?.replies.push(c);
    }
  }
  return roots;
}
