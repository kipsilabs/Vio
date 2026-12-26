import { useMemo, useState } from "react";
import { useLocation, useNavigate } from "react-router";
import type { ItemDetail } from "@/api/types";
import { useStartShuffle } from "@/hooks/queries/shuffles";
import { useRefreshItemMetadata } from "@/hooks/queries/items";
import { useSimilarItems } from "@/hooks/queries/recommendations";
import { useSeasonEpisodes, useSeasons } from "@/hooks/queries/episodes";
import { useLibraryCapabilities } from "@/hooks/queries/admin/libraries";
import { useAmbientColor } from "@/hooks/useAmbientColor";
import { useAuth } from "@/hooks/useAuth";
import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { useCurrentProfile } from "@/hooks/useCurrentProfile";
import { useMissingSeasonsRequestable } from "@/hooks/useCanRequest";
import CastCarousel from "@/components/CastCarousel";
import { buildCrewGroups } from "@/components/castCrewGroups";
import EditMetadataDialog from "@/components/EditMetadataDialog";
import MatchItemDialog from "@/components/MatchItemDialog";
import SplitItemDialog from "@/components/SplitItemDialog";
import PageBack from "@/components/PageBack";
import RecommendationGrid from "@/components/RecommendationGrid";
import DetailHero from "./DetailHero";
import DetailLayout, { DetailSection } from "./DetailLayout";
import { useSeriesDetailWatchTogether } from "@/pages/watchtogether/DetailWatchTogether";
import { useOnViewTranslation } from "@/hooks/useOnViewTranslation";
import EpisodeContent from "./EpisodeContent";
import EpisodeCarousel from "./components/EpisodeCarousel";
import SeasonPicker, { type SeasonAnchor } from "./components/SeasonPicker";
import { selectSeason, rowForEpisode } from "./seriesNavigation";
import { DialogPortalsSuspended } from "@/components/ui/portal-container-context";
import { Button } from "@/components/ui/button";
import { useEpisodeTargetLabel } from "./useEpisodeTargetLabel";
import { useCatalogItemDetail } from "@/hooks/queries/catalogRead";
import { useEpisodePlaybackList } from "./useEpisodePlaybackList";
import MetadataBadges from "./components/MetadataBadges";
import TrailersSection from "./components/TrailersSection";
import ExtrasSection from "./components/ExtrasSection";
import ItemCollectionsRow from "@/components/collections/ItemCollectionsRow";
import ScoreRow from "./components/ScoreRow";
import HeroCrewLine from "./components/HeroCrewLine";
import MediaUserActionBar from "./components/MediaUserActionBar";
import { EpisodeCarouselSkeleton, RecommendationGridSkeleton } from "./components/SectionSkeletons";
import { resolveLeafPrimaryAction, resolveSeriesPrimaryAction } from "./itemDetailLayout";
import { canCurateMetadata as canCurateMetadataForUser } from "@/lib/permissions";
import { hasMachineTranslation } from "./components/machineTranslation";
import { useT } from "@/i18n";

/** Series lead with their creators; one without Creator credits keeps showing its directors. */
const SERIES_LEAD_JOBS = ["Creator", "Director"] as const;

export default function SeriesContent({
  item,
  pendingEpisodeId,
  libraryId,
  showAdvisoryAge,
}: {
  item: ItemDetail & { type: "series" };
  /** The episode the URL already names while its detail loads. */
  pendingEpisodeId?: string;
  /**
   * The page's ?libraryId= scope. Season and episode links keep it, and the
   * match and split dialogs search in it.
   */
  libraryId?: number;
  showAdvisoryAge?: boolean;
}) {
  const t = useT();
  const { translating: overviewTranslating, onTranslate: onTranslateOverview } =
    useOnViewTranslation(selection?.type === "episode" ? undefined : item);
  const navigate = useNavigate();
  const { startShuffle } = useStartShuffle();
  const { search } = useLocation();
  // Follow the item to its new content ID, keeping the query string (such as
  // ?libraryId=) so the page keeps its library scope.
  const followReplacedItem = (contentID: string) =>
    navigate({ pathname: `/item/${contentID}`, search }, { replace: true });
  useAmbientColor(item.backdrop_thumbhash);
  const { user } = useAuth();
  const isAdmin = useIsActingAdmin();
  const capabilities = useLibraryCapabilities(isAdmin).data;
  const canManageTrickplay =
    capabilities?.trickplay === true && capabilities.trickplay_supported === true;
  const { profile: currentProfile } = useCurrentProfile();
  const canCurateMetadata = canCurateMetadataForUser(user, currentProfile);

  const refreshMetadataMutation = useRefreshItemMetadata();

  const scopedItem = useMemo(
    () => (libraryId === undefined ? item : { ...item, library_id: libraryId }),
    [item, libraryId],
  );

  const seasonAnchor = useRef<SeasonAnchor | null>(null);
  const [editOpen, setEditOpen] = useState(false);
  const [matchOpen, setMatchOpen] = useState(false);
  const [splitOpen, setSplitOpen] = useState(false);
  const [requestSeasonsOpen, setRequestSeasonsOpen] = useState(false);
  // Lazy dialogs mount on first open and stay mounted (see useOpenedOnce).
  const matchMounted = useOpenedOnce(matchOpen);
  const splitMounted = useOpenedOnce(splitOpen);
  const orderMounted = useOpenedOnce(orderOpen);
  const requestSeasonsMounted = useOpenedOnce(requestSeasonsOpen);
  const tmdbID = Number(item.tmdb_id) || 0;
  const canRequestSeasons = useMissingSeasonsRequestable(Boolean(currentProfile?.id) && tmdbID > 0);
  const {
    data: seasonsData,
    isLoading: seasonsLoading,
    isPending: seasonsPending,
    isFetching: seasonsFetching,
  } = useSeasons(item.content_id, libraryId);
  const { data: similarData, isLoading: similarLoading } = useSimilarItems(item.content_id);
  const seasons = useMemo(() => seasonsData?.seasons ?? [], [seasonsData?.seasons]);
  const crewGroups = useMemo(() => buildCrewGroups(item.crew ?? [], "Creator"), [item.crew]);

  const title = item.title ?? "";
  const firstYear = item.first_air_date?.slice(0, 4) ?? (item.year ? String(item.year) : undefined);
  const lastYear = item.last_air_date?.slice(0, 4);
  const yearDisplay = firstYear
    ? lastYear && lastYear !== firstYear
      ? `${firstYear}\u2013${lastYear}`
      : firstYear
    : "";

  const firstNetwork = (item.networks ?? [])[0];
  const episodeCount = seasons.reduce((sum, s) => sum + s.episode_count, 0);
  const episode = selection?.type === "episode" ? selection : undefined;
  const switchingEpisode = pendingEpisodeId !== undefined;
  const { hideImages } = useEpisodeSpoilerPrefs();
  const hideBackdrop =
    episode &&
    hideImages &&
    isEpisodeUnwatched(episode.user_data) &&
    isEpisodeStill(episode.backdrop_is_episode_still);
  const artwork = episode?.backdrop_url && !hideBackdrop ? episode : item;
  const [mediaInfo, setMediaInfo] = useState<{
    id: string;
    fileId: number | null;
    open: boolean;
  }>();
  if (mediaInfo && mediaInfo.id !== episode?.content_id) setMediaInfo(undefined);
  const openMediaInfo = (fileId: number | null) => {
    if (episode) setMediaInfo({ id: episode.content_id, fileId, open: true });
  };
  // Keep the series Resume label when leaving its season. A direct link may
  // need a detail read, but a pill switch can reuse the row we just showed.
  const queryClient = useQueryClient();
  const otherSeason =
    selection?.type === "season" && selection.season_number !== item.play_season_number;
  const cachedPlayRow =
    otherSeason && item.play_season_number != null
      ? rowForEpisode(
          queryClient.getQueryData<EpisodesResponse>(
            catalogKeys.seasonEpisodes(item.content_id, item.play_season_number, libraryId),
          )?.episodes ?? [],
          item.play_content_id,
        )
      : undefined;
  const { data: playDetail } = useCatalogItemDetail(
    (otherSeason && !cachedPlayRow) ||
      (!selection && item.play_season_number == null && seasons.length > 1)
      ? item.play_content_id
      : undefined,
    libraryId,
    singleSeasonEpisodes,
  );
  // A single-season show lists its episodes here rather than on a season
  // page, so this page starts the season's on-view translation (the season
  // job covers its episodes) when an episode reports a missing description.
  const singleSeasonPendingLanguage = singleSeasonEpisodesQuery.data?.episodes.find(
    (episode) => episode.pending_translation_language,
  )?.pending_translation_language;
  const { translating: episodesTranslating, onTranslate: onTranslateEpisodes } =
    useOnViewTranslation(
      singleSeason
        ? {
            content_id: singleSeason.content_id,
            pending_translation_language: singleSeasonPendingLanguage,
          }
        : undefined,
    );
  const singleSeasonEpisodeLinkState = singleSeason
    ? {
        parentSeasonHref: buildItemHref({ contentId: singleSeason.content_id, libraryId }),
        parentSeasonLabel: getSeasonDisplayTitle(singleSeason),
        episodeSeriesId: item.content_id,
      }
    : undefined;

  const watchTogether = useSeriesDetailWatchTogether({
    item,
    libraryId,
    seasons,
    seasonsPending,
    seasonsFetching,
  });

  return (
    <DetailLayout
      hero={
        <div className="episode-detail-viewport series-detail-viewport">
          <DetailHero
            variant="series"
            title={title}
            topNav={<PageBack />}
            context={t("web.detail.hero.typeSeries")}
            studioLabel={firstNetwork}
            backdropUrl={item.backdrop_url}
            backdropThumbhash={item.backdrop_thumbhash}
            posterUrl={item.poster_url}
            posterThumbhash={item.poster_thumbhash}
            logoUrl={item.logo_url}
            tagline={item.tagline || undefined}
            metadata={
              <MetadataBadges
                year={yearDisplay || undefined}
                contentRating={item.content_rating || undefined}
                advisoryAge={showAdvisoryAge ? (item.advisory_age ?? undefined) : undefined}
                advisorySource={item.advisory_source || undefined}
                seasonCount={seasons.length || undefined}
                episodeCount={episodeCount || undefined}
              />
            }
            scoreRow={<ScoreRow ratings={item.ratings} />}
            overview={item.overview}
            overviewTranslating={overviewTranslating}
            onTranslateOverview={onTranslateOverview}
            overviewMachineTranslated={hasMachineTranslation(item.machine_translated_fields)}
            taglineMachineTranslated={hasMachineTranslation(
              item.machine_translated_fields,
              "tagline",
            )}
            crewLine={
              <HeroCrewLine
                crew={item.crew ?? []}
                genres={item.genres}
                jobLabel={t("web.detail.overview.createdBy")}
                leadJobs={SERIES_LEAD_JOBS}
              />
            }
            actions={
              <MediaUserActionBar
                compactMobile
                item={item}
                contentId={item.content_id}
                watchTogether={watchTogether.menu}
                playHref={primaryAction.href}
                playLabel={primaryAction.label}
                onRefresh={
                  canCurateMetadata
                    ? (mode) =>
                        refreshMetadataMutation.mutate({
                          item,
                          mode,
                          onReplaced: followReplacedItem,
                        })
                    : undefined
                }
                isRefreshing={refreshMetadataMutation.isPending}
                isAdmin={isAdmin}
                canManageTrickplay={canManageTrickplay}
                canCurateMetadata={canCurateMetadata}
                onEditMetadata={canCurateMetadata ? () => setEditOpen(true) : undefined}
                onMatchItem={canCurateMetadata ? () => setMatchOpen(true) : undefined}
                onSplitItem={canCurateMetadata ? () => setSplitOpen(true) : undefined}
                onRequestSeasons={canRequestSeasons ? () => setRequestSeasonsOpen(true) : undefined}
                onShuffle={
                  episodeCount > 1
                    ? () => startShuffle({ kind: "series", id: item.content_id })
                    : undefined
                }
              />
            }
          />
          {canRequestSeasons ? (
            <RequestSeasonsDialog
              open={requestSeasonsOpen}
              onOpenChange={setRequestSeasonsOpen}
              tmdbID={tmdbID}
              title={title}
            />
          ) : null}

          {(seasonsLoading || seasons.length > 0) && (
            <div
              className={cn(
                "page-shell series-detail-navigation",
                !singleSeason && "series-detail-rail",
              )}
              role="region"
              aria-label={t("web.detail.seasons.navigationRegion")}
            >
              {seasonsLoading ? (
                <SeasonCarouselSkeleton />
              ) : singleSeason ? (
                <section>
                  <div className="mb-5 flex items-center justify-between gap-3">
                    <h2 className="text-xl font-semibold tracking-tight">
                      {t("web.detail.episodes.heading")}
                    </h2>
                    <div className="flex items-center gap-3">
                      <EpisodesTranslationAction
                        translating={episodesTranslating}
                        onTranslate={onTranslateEpisodes}
                      />
                      <span className="text-muted-foreground text-sm">
                        {t("web.detail.seasons.totalCount", {
                          count: singleSeason.episode_count,
                        })}
                      </span>
                    </div>
                  </div>
                  <SeasonEpisodeGrid
                    episodes={singleSeasonEpisodes}
                    playbackEpisodes={singleSeasonPlaybackEpisodes}
                    isLoading={singleSeasonEpisodesQuery.isLoading}
                    pendingEpisodeId={pendingEpisodeId}
                    episodeLinkState={singleSeasonEpisodeLinkState}
                    libraryId={libraryId}
                  />
                </section>
              ) : (
                <SeasonCarousel
                  seasons={seasons}
                  seriesId={item.content_id}
                  libraryId={libraryId}
                />
              )}

              {episode.crew && episode.crew.length > 0 && <CrewList crew={episode.crew} />}
            </div>
          )}
        </>
      }
      overlays={
        <>
          {canCurateMetadata && (
            <EditMetadataDialog item={item} open={editOpen} onOpenChange={setEditOpen} />
          )}
          {canCurateMetadata && editOpen && (
            <ItemMetadataDialogLoader
              libraryId={libraryId}
              item={item}
              onClose={() => setEditOpen(false)}
            />
          )}
          {canCurateMetadata && (
            <SplitItemDialog
              key={`split-${item.content_id}`}
              item={scopedItem}
              open={splitOpen}
              onOpenChange={setSplitOpen}
            />
          )}
          {watchTogether.sheet}
        </>
      }
    >
      {canCurateMetadata && !seasonsLoading && (
        <EpisodeOrderSummary
          disabled={switchingEpisode}
          contentId={item.content_id}
          onChange={() => setOrderOpen(true)}
        />
      )}
      {/* Local extras play in Silo, so they lead; YouTube videos follow. */}
      {item.extras && item.extras.length > 0 && <ExtrasSection extras={item.extras} />}

      {item.videos && item.videos.length > 0 && <TrailersSection videos={item.videos} />}

      {((item.cast?.length ?? 0) > 0 || crewGroups.some((g) => g.members.length > 0)) && (
        <DetailSection title={t("web.detail.sections.castAndCrew")}>
          <CastCarousel cast={item.cast ?? []} crewGroups={crewGroups} limit={12} prefetchPeople />
        </DetailSection>
      )}

      <ItemCollectionsRow contentId={item.content_id} libraryId={libraryId} />

      {similarLoading ? (
        <RecommendationGridSkeleton />
      ) : (
        similarData?.items &&
        similarData.items.length > 0 && <RecommendationGrid items={similarData.items} />
      )}
    </DetailLayout>
  );
}
