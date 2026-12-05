import { problemFieldDetail, V2ProblemError } from "@/api/v2/request";
import { t } from "@/i18n";

/** The reason a new password cannot be submitted, or null. Mirrors the
<<<<<<< HEAD
 * server's limits: at least 8 characters, at most 72 UTF-8 bytes. */
export function newPasswordProblem(password: string, confirmation: string): string | null {
  if (password !== confirmation) return t("web.auth.newPassword.mismatch");
  return newPasswordLengthProblem(password);
=======
 * server's checks (auth.PasswordPolicy), which stay the authority. */
export function newPasswordProblem(
  password: string,
  confirmation: string,
  policy: PasswordPolicy = DEFAULT_PASSWORD_POLICY,
): string | null {
  return newPasswordFieldProblem(password, confirmation, policy)?.message ?? null;
}

/** Which new-password field a refused password is about. */
export type NewPasswordField = "password" | "confirmation";

/** newPasswordProblem, with the field the reason belongs to, so a form can
 * mark that field invalid and point it at the reason. */
export function newPasswordFieldProblem(
  password: string,
  confirmation: string,
  policy: PasswordPolicy = DEFAULT_PASSWORD_POLICY,
): { field: NewPasswordField; message: string } | null {
  if (password !== confirmation) {
    return { field: "confirmation", message: t("web.auth.newPassword.mismatch") };
  }
  const message = newPasswordPolicyProblem(password, policy);
  return message ? { field: "password", message } : null;
>>>>>>> upstream/main
}

/** The reason a new password is outside the server's length limits, or null. */
export function newPasswordLengthProblem(password: string): string | null {
  if ([...password].length < 8) return t("web.auth.newPassword.tooShort");
  if (new TextEncoder().encode(password).length > 72) return t("web.auth.newPassword.tooLong");
  return null;
}

<<<<<<< HEAD
=======
/** The policy's character rules as one hint for under a new-password field,
 * or "" when it has none. Length limits are each form's own hint. */
export function newPasswordRuleHint(policy: PasswordPolicy): string {
  return [
    policy.require_uppercase ? t("web.auth.newPassword.needsUppercase") : null,
    policy.require_special ? t("web.auth.newPassword.needsSpecial") : null,
  ]
    .filter(Boolean)
    .join(" ");
}

/** The hint under a new-password field: the minimum length, then the
 * policy's character rules. */
export function newPasswordHint(policy: PasswordPolicy): string {
  const minimum = policy.minimum_length;
  const length = t("web.auth.newPassword.minLengthHint", { minimum, minimum_text: minimum });
  const rules = newPasswordRuleHint(policy);
  return rules ? `${length} ${rules}` : length;
}

/** Whether a refused password write names this request body member, as
 * the server names the new password it refused, so a form can mark that
 * field. Reads the same first field error passwordErrorMessage shows. */
export function refusedPasswordMember(err: unknown, member: string): boolean {
  return err instanceof V2ProblemError && err.problem.errors?.[0]?.location === `body.${member}`;
}

>>>>>>> upstream/main
/** A readable message for a failed password write: a validation problem's
 * first field detail rather than its generic summary. */
export function passwordErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof V2ProblemError) {
    const field = err.problem.errors?.[0];
    return field ? problemFieldDetail(field) : err.message;
  }
  return err instanceof Error ? err.message : fallback;
}
