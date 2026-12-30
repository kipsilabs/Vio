import {
  useMutation,
  useMutationState,
  useQuery,
  useQueryClient,
  type Query,
} from "@tanstack/react-query";
import { useRef, useState } from "react";
import { toast } from "sonner";

import { V2ProblemError, v2, type V2Body } from "@/api/v2/request";
import { t } from "@/i18n";

import {
  createMediaRequestV2,
  followRequestMediaV2,
  unfollowRequestMediaV2,
} from "@/api/v2/requests";

import { useUnavailableEpisodesAvailable } from "./catalogRead";
import { requestKeys } from "./keys";
import { invalidateRequestSurfaces } from "./useRequests";

/** What a season's missing episode cards offer for requesting the season. */
export type SeasonRequest =
  | { kind: "requestable"; pending: boolean; request: () => void }
  | { kind: "requested" }
  /** Someone else's request covers the season: the viewer can follow it. */
  | { kind: "followable"; following: boolean; pending: boolean; toggle: () => void }
  | { kind: "none" };

const NO_SEASON_REQUEST: SeasonRequest = { kind: "none" };
const SEASON_REQUESTED: SeasonRequest = { kind: "requested" };
const SEASON_REQUEST_MUTATION = ["requests", "season-request"] as const;
const SEASON_FOLLOW_MUTATION = ["requests", "season-follow"] as const;

interface SeasonRequestVariables {
  seriesId: string;
  seasonId: string;
  body: V2Body<"POST /api/v2/requests">;
}

/**
 * A refusal that will not change on retry: a 4xx other than a conflict (409)
 * and temporary failures. Policy can change after a 403, so let a fresh
 * request-state answer decide whether to offer the season again.
 */
function isRequestRefusal(err: unknown): boolean {
  return (
    err instanceof V2ProblemError &&
    err.status >= 400 &&
    err.status < 500 &&
    ![401, 403, 408, 409, 429].includes(err.status)
  );
}

/**
 * Re-reads the title's request states after a post or follow settles. A
 * request has restarted the title's reads on screen already
 * (invalidateRequestSurfaces on success, a title invalidation on failure), so
 * this joins those fresh reads rather than starting more. A follow leaves
 * season states out of its invalidation, so another title's awaited re-read
 * runs on, and passes restart to restart its own title's reads here instead.
 * Two kinds of read still in flight started before the post answered and are
 * cancelled, so their answer cannot release the hold: a season off screen,
 * and a season's first read (an invalidation restarts only a read that
 * already has an answer). Every state of the title is marked stale, and a
 * stale state offers nothing until a read answers, so a season off screen
 * reads again when it is next shown.
 */
async function rereadTitle(
  queryClient: ReturnType<typeof useQueryClient>,
  seriesId: string,
  // Restart the title's reads on screen as well, for a caller that did not.
  restart = false,
) {
  // A first read has no TMDB ID yet. It may belong to another copy of this
  // title, so restart it too if it predates the mutation.
  const unanswered = {
    queryKey: requestKeys.seasonStateAll(),
    predicate: (query: Query) =>
      query.queryKey[2] !== seriesId &&
      query.state.data === undefined &&
      query.state.fetchStatus === "fetching",
  };
  for (const query of queryClient.getQueryCache().findAll(unanswered)) {
    void queryClient.cancelQueries({ queryKey: query.queryKey, exact: true });
    void queryClient.invalidateQueries({ queryKey: query.queryKey, exact: true });
  }
  const queryKey = requestKeys.seasonStateTitle(seriesId);
  await queryClient.cancelQueries({
    queryKey,
    predicate: (query) => !query.isActive() || query.state.data === undefined,
  });
  void queryClient.invalidateQueries({ queryKey, refetchType: "none" });
  return queryClient.refetchQueries({ queryKey, type: "active" }, { cancelRefetch: restart });
}

// What a refusal is remembered by: the season and the request the server
// offered for it, since a season keeps its id when an admin corrects its number.
function refusalKey(seasonId: string, body: unknown): string {
  return `${seasonId} ${JSON.stringify(body)}`;
}

/**
 * A season's request state (getCatalogItemRequestState) and the request it
 * offers. The read is cheap and runs only while enabled, on servers with the
 * unavailable-episodes capability; a failed read offers nothing. Requesting
 * posts the server's body unchanged. Whatever the post's outcome, every
 * season of the title is then read again, and until a read answers the
 * season in flight reads Requesting… (Requested once the post succeeded)
 * and the title's other seasons offer nothing. A failed read keeps holding
 * until a later read answers; the request is never posted again on its own.
 * Only a refusal (see isRequestRefusal) keeps the season from being offered
 * again on this page, for as long as the server offers the same request: it
 * can answer requestable for a season TMDB does not list, then refuse it.
 */
export function useSeasonRequest(
  /** season_number is the number the page shows; a request naming another is not offered. */
  season: { content_id: string; series_id?: string | null; season_number?: number | null },
  libraryId: number | undefined,
  enabled: boolean,
): SeasonRequest {
  const queryClient = useQueryClient();
  const seriesId = season.series_id ?? "";
  const seasonId = season.content_id;
  const available = useUnavailableEpisodesAvailable(enabled && !!seasonId);
  const stateKey = requestKeys.seasonState(seriesId, seasonId, libraryId);
  const state = useQuery({
    queryKey: stateKey,
    queryFn: ({ signal }) =>
      v2("GET /api/v2/catalog/items/{id}/request-state", {
        path: { id: seasonId },
        query: libraryId ? { library_id: String(libraryId) } : {},
        signal,
      }),
    enabled: available && !!seriesId,
    // An admin can disable requests from another client while this page is away.
    staleTime: 0,
    refetchOnWindowFocus: true,
    // The hold below reads isInvalidated from the cache, which renders nothing;
    // a finished read must render the hook even when it answers as before.
    notifyOnChangeProps: ["data", "dataUpdatedAt", "error", "isError", "isFetching"],
  });
  // The season a request from here succeeded for, until its re-read settles.
  const [sentFor, setSentFor] = useState<string | null>(null);
  // The requests the server refused from here, by season and body: an admin
  // can correct a season's number, keeping its id, and that request is new.
  const [refused, setRefused] = useState<ReadonlySet<string>>(() => new Set());
  // When a follow from here last failed, per series: until a read answers
  // after it, a follow chip keeps the state it had; a later successful follow
  // forgets it.
  const [followFailedAt, setFollowFailedAt] = useState<ReadonlyMap<string, number>>(
    () => new Map(),
  );
  // isPending only turns true on the next render, so a double click would
  // otherwise send the request twice.
  const sendingFor = useRef<string | null>(null);
  // The series a follow from here is in flight for, cleared when it settles
  // (one click per series, even before a render sees it pending).
  const followingFor = useRef(new Set<string>());
  const { onSuccess, onError } = mediaRequestCreateCallbacks(queryClient);
  const create = useMutation({
    mutationKey: SEASON_REQUEST_MUTATION,
    retry: false,
    mutationFn: ({ body }: SeasonRequestVariables) => createMediaRequestV2(body),
    onSuccess: (_data, variables) => {
      setSentFor(variables.seasonId);
      onSuccess();
    },
    onError: (err, variables) => {
      if (isRequestRefusal(err)) {
        setRefused((seen) => new Set(seen).add(refusalKey(variables.seasonId, variables.body)));
      }
      // Restart the title's reads on screen, as a success does through
      // invalidateRequestSurfaces: a read that started before the post
      // answered must not release the hold.
      void queryClient.invalidateQueries({
        queryKey: requestKeys.seasonStateTitle(variables.seriesId),
      });
      onError(err);
    },
    // Awaited: the post stays in flight, and the title held, until the re-read settles.
    onSettled: (_data, _err, variables) => rereadTitle(queryClient, variables.seriesId),
  });
  // Following covers the title's active request, so every season of the
  // title reads again once it changes, or once a follow fails (the request
  // may have closed since the read); the chip stays pending until they do.
  const follow = useMutation({
    mutationKey: SEASON_FOLLOW_MUTATION,
    retry: false,
    mutationFn: ({
      tmdbId,
      on,
      seasonId,
    }: {
      seriesId: string;
      seasonId: string;
      tmdbId: number;
      on: boolean;
    }) =>
      on
        ? followRequestMediaV2("series", tmdbId, seasonId).then(() => undefined)
        : unfollowRequestMediaV2("series", tmdbId, seasonId),
    onSuccess: (_data, variables) => {
      toast.success(
        variables.on
          ? t("web.common.requests.toast.following")
          : t("web.common.requests.toast.unfollowed"),
      );
      setFollowFailedAt((failed) => {
        if (!failed.has(variables.seriesId)) return failed;
        const next = new Map(failed);
        next.delete(variables.seriesId);
        return next;
      });
      invalidateRequestSurfaces(queryClient, { exceptSeasonStates: true });
    },
    onError: (err, variables) => {
      toast.error(err instanceof Error ? err.message : t("requests.error.follow"));
      setFollowFailedAt((failed) => new Map(failed).set(variables.seriesId, Date.now()));
    },
    onSettled: async (_data, _err, variables) => {
      // Follows belong to the TMDB title, even across different library copies.
      void queryClient.invalidateQueries({
        queryKey: requestKeys.seasonStateAll(),
        predicate: (query) => {
          const cached = query.state.data as typeof state.data;
          return query.queryKey[2] !== variables.seriesId && cached?.tmdb_id === variables.tmdbId;
        },
      });
      // Restart the title's reads too: one already on screen may have started
      // before the follow was written.
      await rereadTitle(queryClient, variables.seriesId, true);
      followingFor.current.delete(variables.seriesId);
    },
  });
  // Every follow in flight, from this page or one since left, so a series
  // stays pending when the viewer comes back to it.
  const followPending = useMutationState({
    filters: { mutationKey: SEASON_FOLLOW_MUTATION, status: "pending" },
    select: (mutation) => (mutation.state.variables as { seriesId?: string } | undefined)?.seriesId,
  }).includes(seriesId);
  const inFlight = useMutationState({
    filters: { mutationKey: SEASON_REQUEST_MUTATION, status: "pending" },
    select: (mutation) => mutation.state.variables as SeasonRequestVariables | undefined,
  }).filter((variables) => variables?.seriesId === seriesId);

  if (!available) return NO_SEASON_REQUEST;
  if (inFlight.some((variables) => variables?.seasonId === seasonId)) {
    return sentFor === seasonId
      ? SEASON_REQUESTED
      : { kind: "requestable", pending: true, request: () => {} };
  }
  // Only a follow chip outlasts a follow's re-read: it stays pending while the
  // follow is out, and after a failed follow keeps its state until a read
  // answers. Every other chip holds as usual.
  const followable = state.data?.state === "requested" && state.data.requested_by_viewer === false;
  const keepsChip =
    followable && (followPending || state.dataUpdatedAt < (followFailedAt.get(seriesId) ?? 0));
  const held =
    inFlight.length > 0 ||
    (!keepsChip && (state.isError || queryClient.getQueryState(stateKey)?.isInvalidated === true));
  if (held || !state.data) return NO_SEASON_REQUEST;
  const answer = state.data;
  // A renumbering the page has not caught up with yet: the answer is about
  // another season than the one the page shows.
  if (season.season_number != null && answer.season_number !== season.season_number) {
    return NO_SEASON_REQUEST;
  }
  if (answer.state === "requested") {
    const tmdbId = answer.tmdb_id;
    // Only someone else's request can be followed; an answer that does not say
    // whose it is reads plain Requested.
    if (answer.requested_by_viewer !== false || !tmdbId) return SEASON_REQUESTED;
    return {
      kind: "followable",
      following: answer.following,
      pending: followPending,
      toggle: () => {
        if (followPending || followingFor.current.has(seriesId)) return;
        followingFor.current.add(seriesId);
        follow.mutate({ seriesId, seasonId, tmdbId, on: !answer.following });
      },
    };
  }
  if (
    answer.state !== "requestable" ||
    !answer.request ||
    refused.has(refusalKey(seasonId, answer.request))
  ) {
    return NO_SEASON_REQUEST;
  }
  const body = answer.request;
  return {
    kind: "requestable",
    pending: false,
    request: () => {
      if (sendingFor.current === seriesId) return;
      sendingFor.current = seriesId;
      setSentFor(null);
      create.mutate(
        { seriesId, seasonId, body },
        {
          onSettled: (_data, _err, variables) => {
            if (sendingFor.current === variables.seriesId) sendingFor.current = null;
          },
        },
      );
    },
  };
}

function mediaRequestCreateCallbacks(queryClient: ReturnType<typeof useQueryClient>) {
  return {
    onSuccess: () => {
      toast.success(t("web.common.requests.toast.submitted"));
      invalidateRequestSurfaces(queryClient);
    },
    onError: (err: Error) => {
      toast.error(err instanceof Error ? err.message : t("requests.error.create"));
    },
  };
}
