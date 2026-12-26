import { lazy, Suspense, useCallback, useMemo, useState } from "react";
import { episodeAirDateLabel, episodeSubtitle, formatEpisodeCode } from "@/lib/episodeCardLabels";
import { useNavigate } from "react-router";
import { leafUserData, type FileVersion, type ItemDetail, type EpisodeListItem } from "@/api/types";
import type { PlayerSubtitleTrackSignature } from "@/player/types";
import { usePrePlayAudioSelection, usePrePlaySubtitleSelection } from "./usePrePlayTrackSelection";
import { useEpisodeSpoilerPrefs } from "@/hooks/useEpisodeSpoilerPrefs";
import { useAuth } from "@/hooks/useAuth";
import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { useCurrentProfile } from "@/hooks/useCurrentProfile";
import { useOnViewTranslation } from "@/hooks/useOnViewTranslation";
import {
  useRedetectEpisodeIntro,
  useRedetectItemMarkers,
  useRefreshItemMetadata,
} from "@/hooks/queries/items";
import { useAdminMarkerCapabilities } from "@/hooks/queries/admin/markers";
import { useLibraryCapabilities } from "@/hooks/queries/admin/libraries";
import EpisodeParts from "./components/EpisodeParts";
import EpisodeRangeBadge from "@/components/EpisodeRangeBadge";
import ViewTransitionLink from "@/components/ViewTransitionLink";
import {
  episodeRangeCount,
  episodePartsDiffer,
  episodeRangeEnd,
  formatEpisodeRangeCode,
} from "@/lib/episodeRange";
import DetailHero from "./DetailHero";
import { useDetailWatchTogether } from "@/pages/watchtogether/DetailWatchTogether";
import MetadataBadges from "./components/MetadataBadges";
import QualityBadges from "./components/QualityBadges";
import ScoreRow from "./components/ScoreRow";
import HeroCrewLine from "./components/HeroCrewLine";
import WatchedActionBar from "./components/WatchedActionBar";
import {
  selectDefaultPlaybackVariantVersion,
  selectItemVersion,
} from "./components/versionRankingUtils";
import { readRequestedVersion, rememberRequestedFileId } from "@/playback/requestedVersion";
import { resolveSelectedMediaSummary } from "./components/selectedMediaSummary";
import { resolveLeafPrimaryAction } from "./itemDetailLayout";
import {
  canCurateMetadata as canCurateMetadataForUser,
  canEditMarkers as canEditMarkersForUser,
} from "@/lib/permissions";
import { isEpisodeUnwatched } from "@/lib/episodeSpoilers";
import { buildItemHref } from "@/lib/mediaNavigation";
import { formatRuntimeMinutes } from "@/lib/mediaFormat";
import { useQualityPreference } from "@/hooks/queries/qualityPreference";
import {
  applyVersionAvailability,
  applyVersionPlayability,
  useVersionLiveness,
  useVersionPlayability,
} from "@/hooks/queries/versionLiveness";
import { useVersionPlayabilityClient } from "@/hooks/queries/versionPlayabilityClient";
import { CalendarClock } from "lucide-react";
import {
  formatCalendarDate,
  isUpcomingEpisode,
  useEpisodeReleaseCapability,
} from "@/hooks/queries/episodeRelease";
import { hasMachineTranslation } from "./components/machineTranslation";
import { useT } from "@/i18n";
import { useOpenedOnce } from "@/hooks/useOpenedOnce";
import { ItemMetadataDialogLoader } from "@/components/admin/libraries/metadata/ItemMetadataDialogLoader";

const DownloadVersionPicker = lazy(() => import("@/components/DownloadVersionPicker"));
const SubtitleSearchDialog = lazy(() => import("./components/SubtitleSearchDialog"));

export default function EpisodeContent({
  item,
  pendingEpisodeId,
  libraryId,
  series,
  seasonId,
  row,
  onShowMediaInfo,
}: {
  series: ItemDetail;
  seasonId?: string;
  row?: EpisodeListItem;
  onShowMediaInfo?: (fileId: number | null) => void;
  item: ItemDetail;
  /**
   * The episode the URL already names while its detail loads. The carousel
   * highlights it, so the viewer's click reads as pending rather than lost,
   * even though the hero still shows the episode they came from.
   */
  pendingEpisodeId?: string;
  /**
   * The page's ?libraryId= scope. Series, season and episode links keep it;
   * Play does not, because playback always sees every version. The series
   * overview fallback resolves its language in it.
   */
  libraryId?: number;
  onStaleVersion?: (fileId: number) => void;
  /**
   * Reports the viewer's explicit version pick (the in-place choice or the
   * remembered one on this device) so the page's detail read can carry it. The
   * server-derived default is not reported: it would only duplicate the read
   * the page already made.
   */
  onSelectedFileIdChange?: (fileId: number | null) => void;
}) {
  const navigate = useNavigate();
  const { user } = useAuth();
  const isAdmin = useIsActingAdmin();
  const { profile: currentProfile } = useCurrentProfile();
  // The resolution cap comes from the settings contract, where the quality
  // picker writes; the profile column it falls back to is only the pre-cutover
  // choice, since that picker no longer mirrors into it.
  const qualityPreference = useQualityPreference(currentProfile?.quality_preference);
  // The same capability surface a playback start sends, so the versions check
  // can judge each row with the production planner before the viewer picks.
  const { client: playabilityClient, ready: playabilityReady } = useVersionPlayabilityClient();
  const canCurateMetadata = canCurateMetadataForUser(user, currentProfile);
  const canEditMarkers = canEditMarkersForUser(user, currentProfile);
  const [editOpen, setEditOpen] = useState(false);
  const [downloadOpen, setDownloadOpen] = useState(false);
  const [subtitleSearchOpen, setSubtitleSearchOpen] = useState(false);
  // Lazy dialogs mount on first open and stay mounted (see useOpenedOnce).
  const downloadMounted = useOpenedOnce(downloadOpen);
  const subtitleSearchMounted = useOpenedOnce(subtitleSearchOpen);
  const refreshMetadataMutation = useRefreshItemMetadata();
  const redetectMarkersMutation = useRedetectItemMarkers({ introFallback: true });
  const redetectIntroMutation = useRedetectEpisodeIntro();
  // An API node without redetect-markers (rolling deploy, rollback) keeps the
  // older intro-only re-detection.
  const markerCapabilities = useAdminMarkerCapabilities(isAdmin);
  const capabilities = useLibraryCapabilities(isAdmin).data;
  const canManageTrickplay =
    capabilities?.trickplay === true && capabilities.trickplay_supported === true;
  const canRedetectMarkers = markerCapabilities.data?.redetect_markers === true;
  const deleteSubtitlePreference = useDeleteSubtitlePreference();
  const setSubtitlePreference = useSetSubtitlePreference();

  // Version selection state — drives the Play button and inline stream popovers.
  const sortedVersions = useMemo(() => sortByResolution(item.versions ?? []), [item.versions]);
  const userData = leafUserData(item.user_data);
  // The viewer's own pick, remembered on this device. It outlives the server's
  // `last_file_id`, which names whichever row actually served the bytes after
  // a substitution. Read on mount, but only once the profile has resolved: the
  // store is profile-scoped, and a pre-resolution read would alias another
  // profile's pick. A pick made in place is held in state below.
  const requestedProfileId = currentProfile?.id ?? null;
  const requestedVersion = useMemo(
    () => (requestedProfileId ? readRequestedVersion(item.content_id, requestedProfileId) : null),
    [item.content_id, requestedProfileId],
  );
  const requestedFileId = requestedVersion?.fileId ?? null;
  const { hideOverviews } = useEpisodeSpoilerPrefs();
  // Keyed by episode so a reveal survives an on-view translation of the same
  // episode but not navigation to the next one.
  const [revealedOverviewId, setRevealedOverviewId] = useState<string | null>(null);
  // An episode without a description shows its series' overview, in the
  // language the series page shows in this library, and on-view translation
  // follows it. It reveals nothing about the episode, so spoiler protection leaves it
  // visible.
  const hasOwnOverview = !!item.overview?.trim();
  const overviewSource = hasOwnOverview ? item : series;
  const { translating: overviewTranslating, onTranslate: onTranslateOverview } =
    useOnViewTranslation(overviewSource);
  const overviewHidden =
    hasOwnOverview &&
    hideOverviews &&
    isEpisodeUnwatched(item.user_data) &&
    revealedOverviewId !== item.content_id;
  const defaultSelectedVersion = useMemo(
    () =>
      selectDefaultPlaybackVariantVersion(
        sortedVersions,
        item.playback_variants,
        userData,
        qualityPreference,
        item.effective_version_edition_key,
        requestedFileId,
      ),
    [
      qualityPreference,
      item.effective_version_edition_key,
      item.playback_variants,
      requestedFileId,
      sortedVersions,
      userData,
    ],
  );
  const [manualSelectedFileId, setManualSelectedFileId] = useState<number | null>(null);
  // Tracks whether a version picker has been opened; the picker-open path
  // widens the liveness probe from the default version to the whole list.
  const [versionPickersOpened, setVersionPickersOpened] = useState(false);
  const handleVersionPickerOpenChange = useCallback((open: boolean) => {
    if (open) {
      setVersionPickersOpened(true);
    }
  }, []);

  // Check the default-selected version as soon as the page mounts so it can't
  // sit as an unavailable row before any liveness result exists. Only that one
  // version is probed until a picker opens, at which point the full chunked
  // check takes over (results are cached for 5 minutes, so re-opening does not
  // re-fetch). The stamped rows are what the ActionBar derives its
  // force-relink decision from: reading a stale `available` flag would replay
  // a provider pin the server already knows is gone.
  const livenessVersions = useMemo(
    () =>
      versionPickersOpened ? item.versions : defaultSelectedVersion ? [defaultSelectedVersion] : [],
    [defaultSelectedVersion, item.versions, versionPickersOpened],
  );
  const versionLiveness = useVersionLiveness(livenessVersions, true);
  // A cheap, provider-free pass over every row: the picker must know which
  // rows this client can play before it offers them, and the default row must
  // not be an unplayable one. It only adds the playability verdict; liveness
  // above stays the authority for `available`/`failed`.
  const versionPlayability = useVersionPlayability(
    item.versions ?? [],
    playabilityClient,
    playabilityReady,
  );
  const versionsWithPlayability = useMemo(
    () =>
      applyVersionPlayability(
        applyVersionAvailability(sortedVersions, versionLiveness),
        versionPlayability,
      ),
    [sortedVersions, versionLiveness, versionPlayability],
  );

  // The device's requested row is the viewer's own pick, ahead of the server's
  // last-file hint. Either may have left the list since.
  const persistedSelectedFileId =
    manualSelectedFileId ?? requestedFileId ?? userData?.last_file_id ?? null;
  // The page always resolves a playable row: a persisted row the refresh dropped,
  // a failed default, and a currently unavailable default each fall back to the
  // best available row with a notice instead of disabling Play for the episode.
  const explicitPickFileId =
    manualSelectedFileId ?? (requestedVersion?.explicit === true ? requestedFileId : null);
  const versionSelection = useMemo(
    () =>
      selectItemVersion(
        versionsWithPlayability,
        defaultSelectedVersion,
        persistedSelectedFileId,
        explicitPickFileId,
      ),
    [defaultSelectedVersion, explicitPickFileId, persistedSelectedFileId, versionsWithPlayability],
  );
  const selectedVersion = versionSelection.version;
  const versionFallback = versionSelection.fallback;
  // A row the page did not keep must not keep naming itself to the detail read;
  // only a row the catalog still carries and the viewer asked for is a
  // selection.
  const explicitSelectedFileId = versionFallback
    ? null
    : (manualSelectedFileId ?? requestedFileId ?? null);
  useEffect(() => {
    onSelectedFileIdChange?.(explicitSelectedFileId);
  }, [explicitSelectedFileId, onSelectedFileIdChange]);
  // Play must tell the server whether this row is the viewer's or the page's.
  // A pick made in place says so directly; a remembered one only while it is
  // still the row the catalog gives us to play, and only if the viewer named it
  // themselves. An Auto start's row is remembered as a hint, not a pin.
  const explicitFileSelection =
    versionFallback == null &&
    (manualSelectedFileId != null ||
      (requestedVersion?.explicit === true &&
        requestedVersion.fileId === selectedVersion?.file_id));
  const selectedMediaSummary = useMemo(
    () => resolveSelectedMediaSummary(selectedVersion, item.playback_variants, item.runtime ?? 0),
    [item.playback_variants, item.runtime, selectedVersion],
  );
  const audioSelection = usePrePlayAudioSelection(item.content_id, item.series_id, selectedVersion);
  const clearAudioSelection = audioSelection.clear;
  const [subtitleSelectionMode, setSubtitleSelectionMode] = useState<"auto" | "off" | "explicit">(
    "auto",
  );
  const [explicitSubtitleSelection, setExplicitSubtitleSelection] =
    useState<PrePlaySubtitleSelection | null>(null);

  // Reset selection when navigating to a different episode (adjust state during render).
  const [prevContentId, setPrevContentId] = useState(item.content_id);
  if (prevContentId !== item.content_id) {
    setPrevContentId(item.content_id);
    setManualSelectedFileId(null);
    setSubtitleSelectionMode("auto");
    setExplicitSubtitleSelection(null);
    // These dialogs belong to the episode that opened them. A switch that
    // lands mid-animation must not carry one over onto the next episode.
    setMediaInfoOpen(false);
    setEditOpen(false);
    setDownloadOpen(false);
    setSubtitleSearchOpen(false);
  }

  const handleSelectVersion = useCallback(
    (version: FileVersion) => {
      setManualSelectedFileId(version.file_id);
      // Remember the pick across reloads: the server records the row that
      // actually plays, which may be a substitute for this one. The standing
      // travels with it so a later Play still pins this row after a reload.
      rememberRequestedFileId(item.content_id, version.file_id, requestedProfileId, {
        explicit: true,
      });
      // Track indexes belong to a file, so another version starts from Auto.
      clearAudioSelection();
      setSubtitleSelectionMode("auto");
      setExplicitSubtitleSelection(null);
    },
    [item.content_id, requestedProfileId, clearAudioSelection],
  );

  const handleSelectSubtitle = (selection: PrePlaySubtitleSelection) => {
    setSubtitleSelectionMode("explicit");
    setExplicitSubtitleSelection(selection);
    // Persist as the series' override so the choice sticks across visits,
    // exactly like a manual in-player selection (preferences are
    // series-scoped).
    if (item.series_id) {
      setSubtitlePreference.mutate({
        prefId: item.series_id,
        selection,
      });
    }
  };

  const handleResetSubtitleSelection = () => {
    setSubtitleSelectionMode("auto");
    setExplicitSubtitleSelection(null);
    // "Auto" also clears the persisted override saved by a manual in-player
    // selection. Subtitle preferences are series-scoped, so this restores
    // profile-level auto selection for the whole series.
    if (item.series_id) {
      deleteSubtitlePreference.mutate(item.series_id);
    }
  };

  const handleSelectSubtitleOff = () => {
    setSubtitleSelectionMode("off");
    setExplicitSubtitleSelection(null);
    if (item.series_id) {
      setSubtitlePreference.mutate({
        prefId: item.series_id,
        selection: null,
      });
    }
  };
  const preferredSubtitleTrackSignature: PlayerSubtitleTrackSignature | null =
    item.effective_subtitle_track_signature
      ? {
          source:
            item.effective_subtitle_track_signature.source === "downloaded"
              ? "downloaded"
              : item.effective_subtitle_track_signature.source === "external"
                ? "external"
                : item.effective_subtitle_track_signature.source === "embedded"
                  ? "embedded"
                  : undefined,
          language: item.effective_subtitle_track_signature.language,
          codec: item.effective_subtitle_track_signature.codec,
          label: item.effective_subtitle_track_signature.label,
          forced: item.effective_subtitle_track_signature.forced,
          hearing_impaired: item.effective_subtitle_track_signature.hearing_impaired,
        }
      : null;
  const primaryAction = resolveLeafPrimaryAction(item, t("web.detail.actions.playEpisode"));
  const restartHref =
    primaryAction.label === "Resume" && isPlayable
      ? `/watch/${item.content_id}?restart=1`
      : undefined;

  const title = item.title ?? "";
  const seriesTitle = series.title || item.series_title || t("web.detail.hero.typeSeries");
  const seasonNum = item.season_number;
  const episodeNum = item.episode_number;
  const rangeRow = row && episodeRangeCount(row) > 1 ? row : undefined;
  const containingRow = rangeRow?.content_id !== item.content_id ? rangeRow : undefined;
  const partTabsRow = rangeRow && episodePartsDiffer(rangeRow) ? rangeRow : undefined;
  const watchTogether = useDetailWatchTogether({
    item,
    target:
      item.versions && item.versions.length > 0
        ? {
            content_id: item.content_id,
            title: item.title,
            subtitle:
              item.season_number != null && item.episode_number != null
                ? episodeSubtitle(
                    item.episode_labels,
                    item.air_date,
                    item.season_number,
                    item.episode_number,
                    !containingRow && rangeRow ? episodeRangeEnd(rangeRow) : undefined,
                  )
                : (episodeAirDateLabel(item.episode_labels, item.air_date) ?? undefined),
            poster_url: item.poster_url,
            poster_thumbhash: item.poster_thumbhash,
          }
        : null,
    seriesId: item.series_id,
    initialSeasonNumber: item.season_number ?? undefined,
  });
  // Date-labeled episodes already show their air date with the runtime.
  const code =
    seasonNum == null ||
    episodeNum == null ||
    episodeAirDateLabel(item.episode_labels ?? series.episode_labels, item.air_date)
      ? undefined
      : rangeRow && !containingRow
        ? formatEpisodeRangeCode(seasonNum, rangeRow)
        : formatEpisodeCode(seasonNum, episodeNum);
  const heading =
    code && title ? `${code} ${t("web.detail.separator.dot")} ${title}` : code || title;

  return (
    <>
      <DetailHero
        variant="episode"
        title={heading}
        subtitle={
          containingRow && seasonNum != null ? (
            <ViewTransitionLink
              to={buildItemHref({ contentId: containingRow.content_id, libraryId })}
              state={{
                preserveScroll: true,
                episodeSeriesId: series.content_id,
                episodeSeasonNumber: seasonNum,
              }}
              viewTransition={false}
              replace
              itemType="episode"
              className="hover:text-foreground inline-flex items-center gap-2 underline-offset-4 hover:underline"
            >
              <EpisodeRangeBadge episode={containingRow} />
              {t("web.detail.episodes.partOf", {
                code: formatEpisodeRangeCode(seasonNum, containingRow),
                title: containingRow.title,
              })}
            </ViewTransitionLink>
          ) : undefined
        }
        topNav={
          <ViewTransitionLink
            to={buildItemHref({ contentId: seasonId ?? series.content_id, libraryId })}
            itemType={seasonId ? "season" : "series"}
            replace
            state={seasonId ? { seasonSeriesId: series.content_id } : undefined}
            viewTransition={false}
            className="glass glass-hover text-foreground absolute start-4 top-4 z-20 max-w-[85%] truncate rounded-full px-4 py-2 text-sm font-semibold sm:top-6"
          >
            {t("web.detail.seasons.backToSeries", { title: seriesTitle })}
          </ViewTransitionLink>
        }
        hidePoster
        logoUrl={series.logo_url}
        metadata={
          <div className="flex flex-wrap items-center gap-2">
            {rangeRow && <EpisodeRangeBadge episode={rangeRow} className="py-0.5" />}
            <MetadataBadges
              duration={formatRuntimeMinutes(selectedMediaSummary.durationMinutes) || undefined}
            />
            {item.air_date && (
              <span className="metadata-badge">
                {formatDate(item.air_date, "medium") || item.air_date}
              </span>
            )}
            <QualityBadges summary={selectedMediaSummary} />
          </div>
        }
        scoreRow={<ScoreRow ratings={item.ratings} />}
        overview={partTabsRow ? undefined : overviewSource?.overview}
        parts={
          partTabsRow && (
            <EpisodeParts
              key={item.content_id}
              initialPartId={item.content_id}
              episode={partTabsRow}
              hideOverviews={partsHidden}
              detailHidden={overviewHidden}
              onRevealOverview={() => setRevealedOverviewId(item.content_id)}
              clamp
              detailOverview={overviewSource.overview}
              translating={overviewTranslating}
              onTranslate={onTranslateOverview}
              machineTranslated={hasMachineTranslation(overviewSource?.machine_translated_fields)}
            />
          )
        }
        overviewTranslating={overviewTranslating}
        onTranslateOverview={onTranslateOverview}
        overviewMachineTranslated={hasMachineTranslation(overviewSource?.machine_translated_fields)}
        overviewHidden={overviewHidden}
        onRevealOverview={() => setRevealedOverviewId(item.content_id)}
        crewLine={<HeroCrewLine crew={item.crew ?? []} />}
        actions={
          <WatchedActionBar
            compactMobile
            item={item}
            contentId={item.content_id}
            reportKind="episode"
            canAddToCollection={false}
            watchTogether={watchTogether.menu}
            playHref={
              item.versions && item.versions.length > 0 ? `/watch/${item.content_id}` : undefined
            }
            playLabel={primaryAction.label}
            playProgress={primaryAction.progress}
            restartHref={restartHref}
            resumePositionSeconds={
              item.user_data && "position_seconds" in item.user_data
                ? item.user_data.position_seconds
                : undefined
            }
            resumeDurationSeconds={
              item.user_data && "duration_seconds" in item.user_data
                ? item.user_data.duration_seconds
                : undefined
            }
            resumeResolution={
              item.user_data && "last_resolution" in item.user_data
                ? item.user_data.last_resolution
                : undefined
            }
            resumeHdr={
              item.user_data && "last_hdr" in item.user_data ? item.user_data.last_hdr : undefined
            }
            effectiveVersionResolution={item.effective_version_resolution}
            effectiveVersionHdr={item.effective_version_hdr}
            onRefresh={
              canCurateMetadata
                ? (mode) =>
                    refreshMetadataMutation.mutate({
                      item: { ...item, library_id: libraryId },
                      mode,
                      onReplaced: (contentID) =>
                        navigate(buildItemHref({ contentId: contentID, libraryId }), {
                          replace: true,
                        }),
                    })
                : undefined
            }
            isRefreshing={refreshMetadataMutation.isPending}
            onRedetectMarkers={
              !isAdmin
                ? undefined
                : canRedetectMarkers
                  ? (kind) => redetectMarkersMutation.mutate({ itemId: item.content_id, kind })
                  : () => redetectIntroMutation.mutate(item.content_id)
            }
            redetectKind={canRedetectMarkers ? undefined : "intro"}
            isRedetectingMarkers={
              redetectMarkersMutation.isPending || redetectIntroMutation.isPending
            }
            isAdmin={isAdmin}
            canCurateMetadata={canCurateMetadata}
            canEditMarkers={canEditMarkers}
            canManageTrickplay={canManageTrickplay}
            onEditMetadata={canCurateMetadata ? () => setEditOpen(true) : undefined}
            onShowMediaInfo={
              (item.versions?.length ?? 0) > 0
                ? () => onShowMediaInfo?.(selectedVersion?.file_id ?? null)
                : undefined
            }
            versions={item.versions ?? []}
            playbackVariants={item.playback_variants}
            selectedVersion={selectedVersion}
            restartVersion={restartVersion}
            versionPicked={pickedVersion != null}
            onSelectVersion={handleSelectVersion}
            onSelectEdition={handleSelectEdition}
            onDownload={
              user?.download_allowed && (item.versions ?? []).length > 0
                ? () => setDownloadOpen(true)
                : undefined
            }
            onSearchSubtitles={
              (item.versions?.length ?? 0) > 0 ? () => setSubtitleSearchOpen(true) : undefined
            }
            qualityPreference={qualityPreference}
            audioSelectionMode={audioSelection.mode}
            explicitAudioTrackIndex={audioSelection.explicitIndex}
            onSelectAudioTrack={audioSelection.select}
            onResetAudioSelection={audioSelection.reset}
            prePlaySubtitleMode={subtitleSelection.mode}
            explicitSubtitleSelection={subtitleSelection.explicitSelection}
            onSelectSubtitle={subtitleSelection.select}
            onSelectSubtitleOff={subtitleSelection.selectOff}
            onResetSubtitleSelection={subtitleSelection.reset}
            preferredSubtitleLanguage={item.effective_subtitle_language}
            preferredSubtitleTrackSignature={preferredSubtitleTrackSignature}
            subtitleMode={item.effective_subtitle_mode as "off" | "auto" | "always" | undefined}
            showForcedSubtitles={item.effective_show_forced_subtitles}
          />
        }
      />

      {canCurateMetadata && editOpen && (
        <ItemMetadataDialogLoader
          libraryId={libraryId}
          item={item}
          onClose={() => setEditOpen(false)}
        />
      )}
      {downloadMounted && (
        <Suspense fallback={null}>
          <DownloadVersionPicker
            open={downloadOpen}
            onOpenChange={setDownloadOpen}
            versions={downloadVersions}
            partsInOrder
            title={title}
          />
        </Suspense>
      )}
      {subtitleSearchMounted && (
        <Suspense fallback={null}>
          <SubtitleSearchDialog
            open={subtitleSearchOpen}
            onOpenChange={setSubtitleSearchOpen}
            version={selectedVersion}
            title={title}
            preferredLanguage={item.effective_subtitle_language}
          />
        </Suspense>
      )}
      {watchTogether.sheet}
    </>
  );
}
