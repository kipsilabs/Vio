// The fork's settings manifest does not carry ui.card_unstarted_episode_counts
// yet (#6015 waits on the sync-owned locale catalog), so a series or season the
// profile has not started shows no episode count.
export function useUnstartedEpisodeCounts(): boolean {
  return false;
}
