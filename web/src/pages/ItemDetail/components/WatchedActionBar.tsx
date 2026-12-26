import type { ItemDetail } from "@/api/types";
import ActionBar, { type ActionBarProps } from "./ActionBar";
import { useCatchUpAction } from "./useCatchUpAction";
import { useDetailWatchedActions } from "./useDetailWatchedActions";
import { useCallback } from "react";
import { useWatchedStateMutation } from "@/hooks/queries/items";
import { useResetProgressAction } from "@/hooks/queries/progress";
import { getWatchedActionLabel } from "../watchedState";

type WatchedActionProps =
  | "isWatched"
  | "watchedLabel"
  | "onToggleWatched"
  | "isUpdatingWatched"
  | "onMarkUnwatched";

interface WatchedActionBarProps extends Omit<ActionBarProps, WatchedActionProps> {
  item: ItemDetail;
}

/** Keeps mutation lifecycle renders inside the episode action bar. */
export default function WatchedActionBar({ item, ...props }: WatchedActionBarProps) {
  const watchedActions = useDetailWatchedActions(item);

  const catchUp = useCatchUpAction(item, props);
  return (
    <>
      <ActionBar {...props} {...watchedActions} {...catchUp.actions} itemTitle={item.title} />
      {catchUp.dialog}
    </>
  );
}
