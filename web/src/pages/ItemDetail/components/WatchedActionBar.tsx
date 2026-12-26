import { useCallback } from "react";
import type { ItemDetail } from "@/api/types";
import { useWatchedStateMutation } from "@/hooks/queries/items";
import { useResetProgressAction } from "@/hooks/queries/progress";
import { getWatchedActionLabel } from "../watchedState";
import ActionBar, { type ActionBarProps } from "./ActionBar";
import { useCatchUpAction } from "./useCatchUpAction";
import { useDetailWatchedActions } from "./useDetailWatchedActions";

type WatchedActionProps =
  | "isWatched"
  | "watchedLabel"
  | "onToggleWatched"
  | "isUpdatingWatched"
  | "onResetProgress";

interface WatchedActionBarProps extends Omit<ActionBarProps, WatchedActionProps> {
  item: ItemDetail;
}

/** Keeps mutation lifecycle renders inside the episode action bar. */
export default function WatchedActionBar({ item, ...props }: WatchedActionBarProps) {
  const { mutate: toggleWatched, isPending: isUpdatingWatched } = useWatchedStateMutation(item);
  const resetProgress = useResetProgressAction(item);
  const handleToggleWatched = useCallback(
    () => toggleWatched(!(item.user_data?.played ?? false)),
    [item.user_data?.played, toggleWatched],
  );

  return (
    <ActionBar
      {...props}
      historyType={item.type}
      itemTitle={item.title}
      watchedLabel={getWatchedActionLabel(item)}
      isWatched={item.user_data?.played ?? false}
      onToggleWatched={handleToggleWatched}
      isUpdatingWatched={isUpdatingWatched}
      onResetProgress={resetProgress}
    />
  const catchUp = useCatchUpAction(item, props);
  return (
    <>
      <ActionBar {...props} {...watchedActions} {...catchUp.actions} itemTitle={item.title} />
      {catchUp.dialog}
    </>
  );
}
