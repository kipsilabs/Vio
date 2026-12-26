import { useEffect, useRef } from "react";
import { CalendarClock, Play, ChevronLeft, ChevronRight } from "lucide-react";
import type { EpisodeListItem } from "@/api/types";
import { toEpisodeUserState } from "@/components/episodeUserState";
import { isEpisodeStill, isEpisodeUnwatched, SPOILER_IMAGE_CLASS } from "@/lib/episodeSpoilers";
import { decodeThumbhash } from "@/lib/thumbhash";
import { cn } from "@/lib/utils";
import MediaItemMenu from "@/components/MediaItemMenu";
import ViewTransitionLink from "@/components/ViewTransitionLink";
import { episodeLinkLibraryId, type EpisodeNavigationState } from "../itemDetailLayout";
import { useCarouselEmbla } from "@/hooks/useCarouselEmbla";
import { useEpisodeSpoilerPrefs } from "@/hooks/useEpisodeSpoilerPrefs";
import { useMediaQuery } from "@/hooks/useMediaQuery";
import { useOverlayPrefs } from "@/hooks/useOverlayPrefs";
import { isUpcomingEpisode, useEpisodeReleaseCapability } from "@/hooks/queries/episodeRelease";
import type { CardQuickActionMode } from "@/lib/cardQuickActions";
import type { ScrollPreservingState } from "@/hooks/useScrollRestoration";
import { buildItemHref } from "@/lib/mediaNavigation";
import { useT } from "@/i18n";
import EpisodeCardCaption from "./EpisodeCardCaption";
import WatchProgressBar from "@/components/WatchProgressBar";

interface Props {
  season: Season;
  episodes: EpisodeListItem[];
  currentEpisodeNumber: number;
  /** The episode the URL already names while its detail loads. */
  pendingEpisodeId?: string;
  episodeLinkState?: EpisodeNavigationState;
  /** The page's library scope, kept on each episode link. */
  libraryId?: number;
}

export default function EpisodeCarousel({
  season,
  episodes,
  currentEpisodeNumber,
  pendingEpisodeId,
  episodeLinkState,
  libraryId,
}: EpisodeCarouselProps) {
  const t = useT();
  const navigate = useNavigate();
  // Keep observing the overview after closing it so an accepted translation can finish.
  const [panel, setPanel] = useState<"unopened" | "open" | "closed">("unopened");
  const showSeason = panel === "open";
  const [browse, setBrowse] = useState<{ page: number; index: number } | { key: string }>();
  // Only reset season-specific controls. Keep the pill strip and its focus
  // mounted while the new episode list loads.
  const [previousSeason, setPreviousSeason] = useState(season.content_id);
  if (previousSeason !== season.content_id) {
    setPreviousSeason(season.content_id);
    setPanel("unopened");
    setBrowse(undefined);
  }
  const [previousSelection, setPreviousSelection] = useState(selectedId);
  if (previousSelection !== selectedId) {
    setPreviousSelection(selectedId);
    setBrowse(undefined);
  }
  // One translation job covers the season overview and all its episodes.
  const detail = useCatalogItemDetail(
    panel === "unopened" || previousSeason !== season.content_id ? undefined : season.content_id,
    libraryId,
  );
  const { quickActionMode } = useOverlayPrefs();
  // Capability-gated upcoming treatment: older servers without release_state
  // keep today's plain carousel rendering.
  const { data: releaseCapability } = useEpisodeReleaseCapability();
  const releaseSupported = releaseCapability?.available ?? false;
  const { hideImages, hideOverviews } = useEpisodeSpoilerPrefs();
  // Moving between siblings keeps the viewer where they scrolled to: the page
  // keeps its layout, and the carousel re-centres on the new episode.
  const linkState: EpisodeNavigationState & ScrollPreservingState = {
    ...episodeLinkState,
    preserveScroll: true,
  };
  const { emblaApi, emblaRef, canScrollPrev, canScrollNext, scrollPrev, scrollNext } =
    useCarouselEmbla({ options: { slidesToScroll: 1 } });
  // Leave some context on desktop, but lead with the selected card on phones.
  const offset = wide ? 1 : 0;
  const initial =
    cardIndex >= 0
      ? cardIndex - start
      : (position?.index ?? (selected ? Math.max(0, visible.indexOf(selected) - offset) : 0));
  // Reposition only on a deliberate selection or range change, never on a
  // watch status refresh or a drag. Embla trims duplicate snaps at the end.
  useLayoutEffect(() => {
    if (!emblaApi) return;
    const align = () => emblaApi.scrollTo(initial, true);
    align();
    // Availability can arrive after the first list. Embla rebuilds its
    // snap points after layout when cards are inserted ahead of the target.
    emblaApi.on("slidesChanged", align);
    return () => {
      emblaApi.off("slidesChanged", align);
    };
  }, [emblaApi, page, initial, browse, selectedId]);
  function go(index: number, end = false) {
    setBrowse({ page: index, index: end ? EPISODES_PER_PAGE - 1 : 0 });
  }
  function reveal(row: EpisodeListItem) {
    const index = slides.indexOf(row);
    setBrowse({
      page: Math.floor(index / EPISODES_PER_PAGE),
      index: Math.max(0, (index % EPISODES_PER_PAGE) - offset),
    });
  }
  function openEpisode(row: EpisodeListItem, id: string) {
    if (selectedId === id) {
      reveal(row);
      return;
    }
    navigate(buildItemHref({ contentId: id, libraryId: episodeLinkLibraryId(row, libraryId) }), {
      replace: true,
      state: {
        preserveScroll: !!selectedId,
        episodeSeriesId: seriesId,
        episodeSeasonNumber: row.season_number,
      },
    });
  }
  function goTarget() {
    if (!target) return;
    if (selectedId) openEpisode(target, playId ?? target.content_id);
    else reveal(target);
  }
  function arrow(prev: boolean) {
    const canMove = prev ? canScrollPrev : canScrollNext;
    const other = page + (prev ? -1 : 1);
    const disabled = !canMove && (other < 0 || other > lastPage);
    const Icon = prev ? ChevronLeft : ChevronRight;
    return (
      <Button
        type="button"
        variant="secondary"
        size="icon"
        className="size-9 rounded-full aria-disabled:opacity-40"
        aria-disabled={disabled}
        aria-label={t(prev ? "web.detail.carousel.scrollLeft" : "web.detail.carousel.scrollRight")}
        onClick={() => {
          if (disabled) return;
          if (canMove) (prev ? scrollPrev : scrollNext)();
          else go(other, prev);
        }}
      >
        <Icon className="size-4 rtl:rotate-180" aria-hidden="true" />
      </Button>
    );
  }
  return (
    <section
      className="page-shell episode-detail-navigation"
      aria-label={t("web.detail.seasons.navigationRegion")}
    >
      <div className="mb-3 flex flex-wrap items-center gap-1.5 sm:gap-3">
        <h2 className="me-1 text-lg font-bold tracking-tight sm:text-xl">
          {t("web.detail.episodes.heading")}
        </h2>
        {controls}
        {long && (
          <EpisodePicker
            key={season.content_id}
            episodes={episodes}
            slides={slides}
            page={page}
            onSelect={openEpisode}
            episodeLabels={episodeLabels}
            targetLabel={targetLabel}
            onTarget={goTarget}
            onPage={go}
          />
        )}
        {pendingLanguage && <EpisodesTranslationAction {...translation} />}
        <div className="ms-auto flex items-center gap-2">
          <span className="text-muted-foreground me-1 hidden text-sm lg:inline">
            {formatSeasonProgress(season, season.user_data?.watched_count ?? 0)}
          </span>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-9 rounded-full"
            aria-expanded={showSeason}
            aria-label={[getSeasonDisplayTitle(season), t("web.detail.actions.more")].join(
              t("web.detail.separator.dot"),
            )}
            onClick={() => setPanel(showSeason ? "closed" : "open")}
          >
            <ChevronLeft className="text-foreground h-6 w-6" />
          </button>
        )}

        <div ref={emblaRef} className="embla__viewport overflow-hidden py-4 ps-4">
          <ul role="list" className="embla__container flex cursor-grab list-none gap-3">
            {episodes.map((ep) => (
              <EpisodeCarouselCard
                key={ep.content_id}
                ep={ep}
                isCurrent={
                  ep.content_id === pendingEpisodeId || ep.episode_number === currentEpisodeNumber
                }
                episodeLinkState={linkState}
                libraryId={libraryId}
                quickActionMode={quickActionMode}
                upcoming={isUpcomingEpisode(ep, releaseSupported)}
                hideImageIfUnwatched={hideImages}
                hideOverviewIfUnwatched={hideOverviews}
              />
            ))}
          </ul>
        </div>
      )}
      {long && (
        <div className="border-border mt-4 flex flex-wrap items-center justify-between gap-1 border-t pt-2 text-sm">
          <Button
            size="sm"
            variant="ghost"
            className="h-auto max-w-full whitespace-normal"
            disabled={!page}
            aria-label={page > 0 ? undefined : t("web.detail.carousel.scrollLeft")}
            onClick={() => go(page - 1)}
          >
            <ChevronRight className="text-foreground h-6 w-6" />
          </button>
        )}
      </div>
    </div>
  );
}

function EpisodeCarouselCard({
  ep,
  isCurrent,
  episodeLinkState,
  libraryId,
  quickActionMode,
  upcoming,
  hideImageIfUnwatched,
  hideOverviewIfUnwatched,
}: {
  ep: EpisodeListItem;
  isCurrent: boolean;
  episodeLinkState?: EpisodeNavigationState;
  libraryId?: number;
  quickActionMode: CardQuickActionMode;
  upcoming: boolean;
  hideImageIfUnwatched: boolean;
  hideOverviewIfUnwatched: boolean;
}) {
  const t = useT();
  const cardRef = useRef<HTMLDivElement>(null);
  const thumbhashUrl = ep.still_thumbhash ? decodeThumbhash(ep.still_thumbhash) : "";
  const episodeTitle =
    ep.title || t("web.detail.episodes.numbered", { episode: ep.episode_number });
  const episodeHref = buildItemHref({
    contentId: ep.content_id,
    libraryId: episodeLinkLibraryId(ep, libraryId),
  });
  const hideImage =
    hideImageIfUnwatched &&
    isEpisodeStill(ep.still_is_episode_still) &&
    isEpisodeUnwatched(ep.user_data);
  const progress =
    !ep.user_data?.played &&
    (ep.user_data?.position_seconds ?? 0) > 0 &&
    (ep.user_data?.duration_seconds ?? 0) > 0
      ? Math.max(
          0,
          Math.min(
            100,
            ((ep.user_data?.position_seconds ?? 0) / (ep.user_data?.duration_seconds ?? 1)) * 100,
          ),
        )
      : null;

  return (
    <li data-episode={ep.episode_number} className="embla__slide shrink-0">
      <div ref={cardRef} className="media-card-longpress group/card w-[240px]">
        <div className="relative">
          <ViewTransitionLink
            to={episodeHref}
            state={episodeLinkState}
            prefetchOn="intent"
            aria-current={isCurrent ? "page" : undefined}
            className="block"
          >
            <div
              className={cn(
                "surface-panel-subtle relative aspect-video overflow-hidden rounded-[1.1rem] border bg-no-repeat transition-[border-color,box-shadow] duration-200",
                isCurrent
                  ? "border-transparent shadow-[0_0_0_2px_var(--primary)]"
                  : "border-border/30",
              )}
              style={
                !hideImage && thumbhashUrl
                  ? { backgroundImage: `url(${thumbhashUrl})`, backgroundSize: "cover" }
                  : undefined
              }
            >
              {ep.still_url ? (
                <img
                  src={ep.still_url}
                  alt={episodeTitle}
                  className={cn(
                    "h-full w-full object-cover",
                    upcoming && "opacity-45 saturate-50",
                    hideImage && SPOILER_IMAGE_CLASS,
                  )}
                  loading="lazy"
                  decoding="async"
                />
              ) : upcoming ? (
                <div className="bg-accent/30 flex h-full w-full items-center justify-center">
                  <CalendarClock
                    size={28}
                    className="text-muted-foreground/50"
                    aria-label="Upcoming"
                  />
                </div>
              ) : (
                <div className="bg-accent/30 flex h-full w-full items-center justify-center">
                  <Play size={28} className="text-muted-foreground/30" />
                </div>
              )}
              {upcoming && ep.still_url && (
                <div className="absolute inset-0 flex items-center justify-center bg-black/35">
                  <span className="metadata-badge gap-1">
                    <CalendarClock className="size-3" aria-hidden="true" />
                    Upcoming
                  </span>
                </div>
              )}
              {isCurrent && (
                <div className="bg-primary text-primary-foreground pointer-events-none absolute start-2.5 top-2.5 z-10 flex items-center gap-1.5 rounded-full px-2.5 py-1 text-[0.625rem] leading-none font-semibold tracking-[0.08em] uppercase shadow-[0_2px_8px_rgb(0_0_0/0.28)]">
                  <span className="relative flex size-1.5">
                    <span className="bg-primary-foreground absolute inline-flex h-full w-full animate-ping rounded-full opacity-60" />
                    <span className="bg-primary-foreground relative inline-flex size-1.5 rounded-full" />
                  </span>
                  {t("web.detail.episodes.nowViewing")}
                </div>
              )}
              {progress != null && <WatchProgressBar percent={progress} />}
            </div>
          </ViewTransitionLink>
          <MediaItemMenu
            contentId={ep.content_id}
            mediaType="episode"
            userState={toEpisodeUserState(ep.user_data)}
            variant="wide"
            showCollectionActions={false}
            showWatchedShortcut
            hasPartialProgress={progress != null}
            hasResumePosition={(ep.user_data?.position_seconds ?? 0) > 0}
            quickActionMode={quickActionMode}
            longPressRef={cardRef}
            itemTitle={episodeTitle}
          />
        </div>
        <ViewTransitionLink
          to={episodeHref}
          state={episodeLinkState}
          aria-current={isCurrent ? "page" : undefined}
          className="block"
        >
          <EpisodeCardCaption
            episode={ep}
            hideOverview={hideOverviewIfUnwatched && isEpisodeUnwatched(ep.user_data)}
            isCurrent={isCurrent}
            notice={upcoming ? "Upcoming" : undefined}
          />
        </ViewTransitionLink>
      </div>
    </li>
  );
}
