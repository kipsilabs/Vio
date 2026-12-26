import { useRef } from "react";
import { Play } from "lucide-react";
import type { EpisodeListItem } from "@/api/types";
import CardPlayOverlay from "@/components/CardPlayOverlay";
import { toEpisodeUserState } from "@/components/episodeUserState";
import MediaItemMenu from "@/components/MediaItemMenu";
import UnreadableFileBadge, { episodeFilesUnreadable } from "@/components/UnreadableFileBadge";
import CardOverlays from "@/components/overlays/CardOverlays";
import ViewTransitionLink from "@/components/ViewTransitionLink";
import type { CardQuickActionMode } from "@/lib/cardQuickActions";
import { buildItemHref } from "@/lib/mediaNavigation";
import { isEpisodeStill, isEpisodeUnwatched, SPOILER_IMAGE_CLASS } from "@/lib/episodeSpoilers";
import { overlayDataFromEpisodeListItem, type CardOverlayPrefs } from "@/lib/overlays";
import { cn } from "@/lib/utils";
import { useT } from "@/i18n";
import EpisodeCardCaption from "./EpisodeCardCaption";
import type { EpisodeSpoilerPrefs } from "@/hooks/useEpisodeSpoilerPrefs";
import { episodeLinkLibraryId } from "../itemDetailLayout";
import WatchProgressBar from "@/components/WatchProgressBar";

export default function EpisodeCard({
  episode,
  playbackEpisode,
  current,
  preserveScroll,
  seriesId,
  libraryId,
  overlayPrefs,
  quickActionMode,
  releaseSupported,
  spoilerPrefs,
  onPrefetch,
}: {
  episode: EpisodeListItem;
  playbackEpisode: EpisodeListItem;
  current: boolean;
  preserveScroll: boolean;
  seriesId: string;
  libraryId?: number;
  overlayPrefs: CardOverlayPrefs | null;
  quickActionMode: CardQuickActionMode;
  releaseSupported: boolean;
  spoilerPrefs: EpisodeSpoilerPrefs;
  onPrefetch: () => void;
}) {
  const t = useT();
  const cardRef = useRef<HTMLDivElement>(null);
  const prefetchHandlers = useDwellPrefetch(onPrefetch);
  const hasPartialProgress =
    !episode.user_data?.played &&
    (episode.user_data?.position_seconds ?? 0) > 0 &&
    (episode.user_data?.duration_seconds ?? 0) > 0;
  const episodeTitle =
    episode.title || t("web.detail.episodes.numbered", { episode: episode.episode_number });
  const unwatched = isEpisodeUnwatched(episode.user_data);
  const hideImage =
    spoilerPrefs.hideImages && unwatched && isEpisodeStill(episode.still_is_episode_still);
  const hideOverview = spoilerPrefs.hideOverviews && unwatched;
  const episodeLibraryId = episodeLinkLibraryId(episode, libraryId);
  const episodeHref = buildItemHref({
    contentId: episode.content_id,
    libraryId: episodeLibraryId,
  });
  const episodeState = {
    preserveScroll,
    episodeSeriesId: seriesId,
    episodeSeasonNumber: episode.season_number,
  };
  const unreadable = episodeFilesUnreadable(playbackEpisode);
  const playable = (playbackEpisode.files ?? []).some((file) => !file.unreadable);

  return (
    <div ref={cardRef} className="group/card media-card-longpress">
      <div className="group/media relative">
        <ViewTransitionLink
          to={episodeHref}
          state={episodeState}
          viewTransition={false}
          replace
          aria-current={current ? "true" : undefined}
          prefetchOn="intent"
          itemType="episode"
          className="group block"
        >
          <div
            className={cn(
              "media-card-image relative aspect-video",
              current && "ring-primary ring-offset-background ring-2 ring-offset-2",
            )}
          >
            {episode.still_url ? (
              <img
                src={episode.still_url}
                alt={episodeTitle}
                decoding="async"
                className={cn(
                  "h-full w-full object-cover transition-transform duration-300",
                  upcoming && "opacity-45 saturate-50",
                  hideImage ? SPOILER_IMAGE_CLASS : "group-hover:scale-[1.03]",
                )}
                loading="lazy"
              />
            ) : upcoming ? (
              <div className="flex h-full w-full items-center justify-center">
                <CalendarClock
                  size={32}
                  className="text-muted-foreground/50"
                  aria-label="Upcoming"
                />
              </div>
            ) : (
              <div className="flex h-full w-full items-center justify-center">
                <Play size={32} className="text-muted-foreground/30" />
              </div>
            )}
            <CardOverlays
              data={overlayPrefs ? overlayDataFromEpisodeListItem(episode) : null}
              prefs={overlayPrefs}
              userState={toEpisodeUserState(episode.user_data)}
              variant="wide"
              hasProgressBar={hasPartialProgress}
            />
            {/* Hover dim behind the play button */}
            {playable && <div className="media-card-hover-dim absolute inset-0" />}
            {hasPartialProgress && (
              <div className="absolute inset-x-2 bottom-1.5 h-[3px] overflow-hidden rounded-full bg-black/40">
                <div
                  className="progress-fill h-full rounded-full"
                  style={{
                    width: `${Math.max(
                      0,
                      Math.min(
                        100,
                        ((episode.user_data?.position_seconds ?? 0) /
                          (episode.user_data?.duration_seconds ?? 1)) *
                          100,
                      ),
                    )}%`,
                    background: "var(--primary)",
                  }}
                />
              </div>
            )}
          </div>
        </ViewTransitionLink>
        {playable && (
          <CardPlayOverlay contentId={episode.content_id} title={episodeTitle} type="episode" />
        )}
        <MediaItemMenu
          libraryId={episodeLibraryId}
          contentId={episode.content_id}
          mediaType="episode"
          userState={toEpisodeUserState(episode.user_data)}
          variant="wide"
          showCollectionActions={false}
          showWatchedShortcut
          hasPartialProgress={hasPartialProgress}
          hasResumePosition={(episode.user_data?.position_seconds ?? 0) > 0}
          quickActionMode={quickActionMode}
          longPressRef={cardRef}
          itemTitle={episodeTitle}
        />
      </div>
      <ViewTransitionLink
        to={episodeHref}
        state={episodeState}
        viewTransition={false}
        replace
        aria-current={current ? "true" : undefined}
        itemType="episode"
        className="block"
      >
        <EpisodeCardCaption
          episode={episode}
          isCurrent={current}
          episodeLabels={episodeLabels}
          hideOverview={hideOverview}
          notice={unreadable && <UnreadableFileBadge />}
        />
      </ViewTransitionLink>
    </div>
  );
}
