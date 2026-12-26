import { t } from "@/i18n";
import {
  captureProfileRequestContext,
  isCapturedProfileAuthorityActive,
  StaleApiRequestContextError,
} from "@/api/client";
import { v2, V2ProblemError } from "./request";
import { captureSessionIdentity } from "@/api/client";
import { isSessionIdentityCurrent } from "@/api/client";
import { problemId } from "./problemId";

/** The account has as many downloads as it may; the message says so to the user. */
export class DownloadLimitError extends Error {}

// Browser navigation cannot send headers. An ordinary API request, which does
// carry the selected profile and its PIN proof, mints a short-lived link bound
// to that profile and file; the navigation URL carries only that link, never
// the account access token.
export async function launchDirectDownload(
  fileId: number,
  isCurrent: () => boolean,
): Promise<void> {
  if (!Number.isSafeInteger(fileId) || fileId <= 0)
    throw new Error(t("web.common.errors.fileIdInvalid"));
  const profileContext = captureProfileRequestContext();
  const requireCurrent = () => {
    if (!profileContext || !isCurrent() || !isCapturedProfileAuthorityActive(profileContext))
      throw new StaleApiRequestContextError();
  };
  requireCurrent();
  let url: string;
  let res: Response;
  try {
    const link = await v2("POST /api/v2/direct-download/links", {
      body: { file_id: String(fileId) },
      profileContext: profileContext!,
    });
    requireCurrent();
    url = link.url;
    // One probe only: no refresh replay, link replacement or proxy URL invention.
    res = await fetch(url, { method: "HEAD", cache: "no-store" });
  } catch (error) {
    // A rejected mint or probe must not report into a replacement authority either.
    requireCurrent();
    if (error instanceof V2ProblemError && error.status === 429)
      throw new DownloadLimitError(t("web.common.errors.downloadLimit"));
    throw error;
  }
  requireCurrent();
  if (res.status !== 200)
    throw new Error(t("web.common.errors.downloadUnavailable", { status: res.status }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = "";
  anchor.referrerPolicy = "no-referrer";
  // HEAD is only an observation. The browser GET independently reauthorizes;
  // launch is not proof of successful transfer or durable local storage.
  anchor.click();
}

/** A direct-download attempt the user must be told about, with a concrete reason. */
export class DirectDownloadError extends Error {
  /** The HTTP status that refused the attempt, or 0 for a non-HTTP failure. */
  readonly status: number;
  /**
   * The v2 problem identifier (`file_unavailable`, `file_access_denied`, …)
   * when the server answered with a Problem Details body; otherwise "". The
   * identifier distinguishes a stale file_id, which needs a version refresh,
   * from an access refusal, which needs the denial text.
   */
  readonly code: string;

  constructor(status: number, message: string, code = "") {
    super(message);
    this.name = "DirectDownloadError";
    this.status = status;
    this.code = code;
  }
}

/** Plain-language reason for a refused direct-download response. */
export function directDownloadErrorMessage(status: number, code = ""): string {
  switch (code) {
    case "file_unavailable":
      return "This version is no longer available. Refresh the list to see current versions.";
    case "file_access_denied":
      return "You do not have access to this file.";
    case "format_unavailable":
      return "This version can't be downloaded as a file. Play it instead.";
  }
  switch (status) {
    case 401:
      return "Your session ended. Sign in again to download.";
    case 403:
      return "Downloads are not allowed for this account.";
    case 404:
      return "This file is no longer available to download.";
    case 416:
      return "The server could not read this file to download.";
    case 503:
      return "Downloads are temporarily unavailable. Try again.";
    default:
      return `Download could not be started (HTTP ${status}).`;
  }
}

/**
 * Whether a refusal means the selected file_id no longer resolves, so the
 * caller should re-fetch the item's versions instead of only toasting. A bare
 * 404 on the direct-download URL has the same corrective action as the
 * server's `file_unavailable` code.
 */
export function isStaleFileError(error: unknown): boolean {
  return (
    error instanceof DirectDownloadError &&
    (error.code === "file_unavailable" || error.status === 404)
  );
}

/**
 * A preflighted direct-download link. The URL is the server-minted,
 * profile-bound direct-download URL; the browser navigates to it when the user
 * clicks the save link, so there is no object URL to own or revoke and no
 * account credential in the URL.
 */
export interface PreparedDirectDownload {
  /** The direct-download URL the explicit save link points at. */
  readonly url: string;
  /** Filename suggested by the server, or a safe fallback. */
  readonly filename: string;
}

// Browser navigation cannot set headers or headers-backed authority, so the
// server mints a link bound to the selected profile and the one file
// (`dl`), and the navigation URL carries only that link. A refusal while
// minting surfaces as a DirectDownloadError with the server's reason.
//
// The ranged GET is a preflight, not delivery proof: it establishes that the
// link still resolves so a refusal surfaces as text instead of a silent
// navigation. The bytes are never fetched here — the explicit save link's own
// navigation performs the transfer, with real user activation behind it.
// Abort is threaded through the mint and the preflight via `signal`; the
// transfer itself is browser-owned navigation, so there is nothing for JS to
// abort or revoke on the save path.
export async function prepareDirectDownload(
  fileId: number,
  isCurrent: () => boolean,
  signal: AbortSignal,
  filenameHint?: string,
): Promise<PreparedDirectDownload> {
  if (!Number.isSafeInteger(fileId) || fileId <= 0)
    throw new DirectDownloadError(0, "Invalid file ID.");
  const identity = captureSessionIdentity();
  const profile = captureProfileRequestContext();
  const requireCurrent = () => {
    if (
      signal.aborted ||
      !isCurrent() ||
      !isSessionIdentityCurrent(identity) ||
      (profile && !isCapturedProfileAuthorityActive(profile))
    )
      throw new StaleApiRequestContextError();
  };
  requireCurrent();
  if (!profile) throw new StaleApiRequestContextError();

  let url: string;
  try {
    const link = await v2("POST /api/v2/direct-download/links", {
      body: { file_id: String(fileId) },
      profileContext: profile,
    });
    requireCurrent();
    url = link.url;
  } catch (error) {
    // A rejected mint must not report into a replacement authority either.
    requireCurrent();
    if (error instanceof V2ProblemError) {
      throw new DirectDownloadError(
        error.status,
        directDownloadErrorMessage(error.status, error.problemType),
        error.problemType,
      );
    }
    throw error;
  }

  let probeRes: Response;
  try {
    probeRes = await fetch(url, {
      method: "GET",
      headers: { Range: "bytes=0-0" },
      cache: "no-store",
      signal,
    });
  } catch (error) {
    // A rejected or aborted probe must not report into a replacement authority.
    requireCurrent();
    throw error;
  }
  requireCurrent();
  if (!probeAccepted(probeRes.status)) {
    const code = await probeProblemCode(probeRes);
    requireCurrent();
    throw new DirectDownloadError(
      probeRes.status,
      directDownloadErrorMessage(probeRes.status, code),
      code,
    );
  }
  // Only the status and headers are needed. Cancel the one-byte probe body so
  // the connection is released instead of left half-read; aborting `signal`
  // while the probe was in flight cancels the transfer the same way.
  void probeRes.body?.cancel().catch(() => undefined);
  return {
    url,
    filename: filenameFromDisposition(probeRes.headers.get("Content-Disposition"), filenameHint),
  };
}

/** Reads the problem identifier out of a refusal body, or "" when it is absent. */
async function probeProblemCode(res: Response): Promise<string> {
  try {
    const parsed = JSON.parse(await res.text()) as { type?: unknown };
    if (typeof parsed?.type === "string") return problemId({ type: parsed.type });
  } catch {
    // A non-JSON body (a proxy error page, an empty body) carries no code.
  }
  return "";
}

function decodeFilenamePart(value: string): string {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

/** A filesystem-safe filename from Content-Disposition, falling back to the caller's hint. */
function filenameFromDisposition(header: string | null, hint?: string): string {
  const match = header?.match(/filename\*?=(?:UTF-8''|")?([^";]+)/i);
  const candidate = (match ? decodeFilenamePart(match[1]?.trim() ?? "") : (hint ?? ""))
    .replace(/[\p{Cc}\\/]+/gu, "_")
    .trim();
  return candidate.length > 0 ? candidate : "download";
}

/** Whether a probe status authorizes the file (200 full body or 206 partial). */
function probeAccepted(status: number): boolean {
  return status === 200 || status === 206;
}
