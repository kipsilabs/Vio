import { RotateCcw, RotateCw } from "lucide-react";

/* ─────────────────────────────────────────────────────────────────────
   Internal building blocks
   ───────────────────────────────────────────────────────────────────── */

/** Invisible placeholder that reserves the exact footprint of a CircleButton
 *  so the playback cluster stays symmetric when a neighboring episode isn't
 *  available (first/last episode in a series). */
export function ClusterSlotSpacer({ size }: { size: "sm" | "md" }) {
  const sizing = size === "md" ? "h-12 w-12 sm:h-14 sm:w-14" : "h-10 w-10 sm:h-11 sm:w-11";
  return <div aria-hidden="true" className={sizing} />;
export function TitleBlock({
  title,
  subtitleLabel,
  chapterTitle,
  endsAt,
  times,
}: {
  title?: string;
  subtitleLabel?: string;
  chapterTitle?: string;
  /** "Ends 7:02 PM", while the length is known. */
  endsAt?: string | null;
  /**
   * Elapsed time and, once known, the length: a time line of their own,
   * followed by `endsAt`.
   */
  times?: { elapsed: string; total?: string };
}) {
  // The chapter title is metadata and reads in its own direction.
  const meta = [
    { text: subtitleLabel },
    { text: chapterTitle, isTitle: true },
    { text: times ? null : endsAt },
  ].filter((part): part is { text: string; isTitle?: boolean } => Boolean(part.text));
  return (
    <div className="player-compact-metadata flex min-w-0 flex-1 flex-col gap-1">
      {title ? (
        <div dir="auto" className="hud-title bidi-text truncate" title={title}>
          {title}
        </div>
      ) : null}
      {meta.length > 0 ? (
        <div
          className="hud-meta overflow-hidden"
          title={meta.map((part) => part.text).join(` ${SEPARATOR} `)}
        >
          {meta.map((part, index) => (
            // The first part gives way last: it is cut only when it alone is too long.
            <span
              key={index}
              className={cn(
                "flex min-w-0 items-center gap-2",
                index === 0 && "max-w-full shrink-0",
              )}
            >
              {index > 0 ? <span aria-hidden="true" className="hud-dot" /> : null}
              <span
                dir={part.isTitle ? "auto" : undefined}
                className={cn("truncate", part.isTitle && "bidi-text")}
              >
                {part.text}
              </span>
            </span>
          ))}
        </div>
      ) : null}
      {times ? (
        <div className="hud-meta tabular-nums">
          {/* Clock times read left to right in every language. */}
          <span dir="ltr" className="shrink-0">
            {times.elapsed}
            {times.total ? (
              <>
                {" "}
                {TIME_SEPARATOR} {times.total}
              </>
            ) : null}
          </span>
          {endsAt ? (
            <>
              <span aria-hidden="true" className="hud-dot" />
              <span className="truncate">{endsAt}</span>
            </>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

export function TransportButton({
  label,
  onClick,
  children,
}: {
  label: string;
  onClick?: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      className="hud-glass-btn hud-transport-btn"
      aria-label={label}
      title={label}
      onClick={onClick}
    >
      {children}
    </button>
  );
}

/** Curved arrow with the skip-seconds number centered in the loop. */
export function SkipIcon({
  direction,
  seconds,
}: {
  direction: "back" | "forward";
  seconds: number;
}) {
  const Arrow = direction === "back" ? RotateCcw : RotateCw;
  return (
    <span className="relative flex h-7 w-7 items-center justify-center">
      <Arrow className="h-7 w-7" strokeWidth={1.6} />
      <span className="absolute inset-0 flex items-center justify-center pb-[1px] text-[8.5px] font-semibold tracking-tight tabular-nums">
        {seconds}
      </span>
    </span>
  );
}
