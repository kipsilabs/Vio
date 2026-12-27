import { useState } from "react";

import { cn } from "@/lib/utils";
import { useBranding } from "@/hooks/useBranding";

/** White-text wordmark; Vio only paints dark surfaces. */
const VIO_WORDMARK_SRC = "/vio-wordmark-sidebar.png";
const VIO_MARK_SRC = "/vio-icon-128.webp";
// Servers older than the 128 px mark lack it. During a rolling upgrade a new
// bundle can request it from one of them, so fall back to the full-size icon.
const VIO_MARK_FALLBACK_SRC = "/vio-icon-1024.png";

export type VioBrandVariant = "wordmark" | "mark";

interface VioBrandProps {
  className?: string;
  imageClassName?: string;
  variant?: VioBrandVariant;
}

export function VioBrand({ className, imageClassName, variant = "wordmark" }: VioBrandProps) {
  const isMark = variant === "mark";
  const { serverName, wordmarkUrl, markUrl } = useBranding();
  const [markFailed, setMarkFailed] = useState(false);
  const defaultMark = markFailed ? VIO_MARK_FALLBACK_SRC : VIO_MARK_SRC;
  const src = isMark ? (markUrl ?? defaultMark) : (wordmarkUrl ?? VIO_WORDMARK_SRC);

  return (
    <span className={cn("block shrink-0", !isMark && "overflow-hidden", className)}>
      <img
        src={src}
        alt={serverName}
        onError={src === VIO_MARK_SRC ? () => setMarkFailed(true) : undefined}
        className={cn("h-full w-full object-contain", isMark && "rounded-lg", imageClassName)}
      />
    </span>
  );
}
