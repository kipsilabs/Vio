package catalog

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

func ensureTrackLanguages(tracks []models.AudioTrack) []models.AudioTrack {
	// One implementation shared with the playback start path: the picker marker
	// and the planner's audio selection must resolve MULTI/DUAL titles from the
	// same backfilled language view.
	return playback.BackfillAudioTrackLanguages(tracks)
}

// virtualMediaContainer is the container sentinel a provider-backed virtual
// row carries.
const virtualMediaContainer = "virtual"

// isVirtualMediaFile reports whether a media file row is a zero-storage
// virtual candidate (provider-backed) rather than a local file. Mirrors the
// canonical models check (Container == "virtual" or a virtual:// path,
// case-insensitive): local liveness (missing_since) never applies to virtual
// rows, and their health signal is the failed_at stamp instead.
func isVirtualMediaFile(f *models.MediaFile) bool {
	return f != nil && (f.Container == virtualMediaContainer || strings.HasPrefix(strings.ToLower(f.FilePath), "virtual://"))
}

// versionAvailability returns the durable per-version health signal as a
// pointer so the JSON field is omitted when the version is available (absent
// means available/unknown) and false when it is not: a virtual candidate is
// unavailable when stamped failed (failed_at set), a local file when marked
// missing (missing_since set).
func versionAvailability(f *models.MediaFile) *bool {
	if f == nil {
		return nil
	}
	available := isVirtualMediaFile(f) && f.FailedAt == nil || !isVirtualMediaFile(f) && f.MissingSince == nil
	if available {
		return nil
	}
	return boolPtr(false)
}

// virtualExactReleaseKey identifies an unprobed virtual row's exact release
// identity for duplicate collapse: content, size and the concrete candidate
// URI. Local files return "", so they are never part of the virtual dedup.
func virtualExactReleaseKey(f *models.MediaFile) string {
	if f == nil || !isVirtualMediaFile(f) {
		return ""
	}
	return f.ContentID + "\x00" + strconv.FormatInt(f.FileSize, 10) + "\x00" + f.FilePath
}

// virtualConcreteCandidateID returns the row's concrete provider candidate id (the
// ?result= hash), or "" for a provider-neutral row.
func virtualConcreteCandidateID(uri string) string {
	parsed, err := url.Parse(strings.TrimSpace(uri))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.Query().Get("result"))
}

// virtualConcreteReleaseKey identifies a virtual row by the concrete provider
// candidate it names, independent of the neutral path the row was stored under.
//
// It exists because one provider candidate can be registered under more than one
// virtual path: the same release was listed under two of the item's provider title
// ids (`1375646` and `tt34385135` in the measured case), so the neutral-path key
// treated them as different releases and the compat PlaybackInfo answered three
// sources for one file, two of them unprobed and one probed. A ?result= hash names
// one provider listing entry, so two rows carrying the same hash are the same bytes
// regardless of the path prefix. The presentation identity is part of the key so a
// release used as two parts of one edition is never merged.
func virtualConcreteReleaseKey(f *models.MediaFile) string {
	if f == nil || !isVirtualMediaFile(f) {
		return ""
	}
	candidate := virtualConcreteCandidateID(f.FilePath)
	if candidate == "" {
		return ""
	}
	return f.ContentID + "\x00" + candidate + "\x00" + f.EditionKey + "\x00" + f.PresentationKind + "\x00" +
		f.PresentationGroupKey + "\x00" + strconv.Itoa(f.PresentationPartIndex)
}

// virtualRowFailed reports whether the catalog stamped this row failed_at: the
// release was tried and produced no bytes. It is the durable liveness signal for
// a virtual candidate (see virtualVersionAvailability), so a duplicate collapse
// must never let a failed row stand in for a live one of the same bytes.
func virtualRowFailed(f *models.MediaFile) bool {
	return f != nil && f.FailedAt != nil
}

// forgetKeptProbedRelease drops a row the liveness rule displaced from the
// probed-release index the neutral-key path consults, so a row the item no
// longer lists cannot collapse a later one against it.
func forgetKeptProbedRelease(byNeutral map[string][]*models.MediaFile, kept *models.MediaFile) {
	if kept == nil || kept.ProbeUpdatedAt == nil {
		return
	}
	key := virtualNeutralReleaseKey(kept)
	if key == "" {
		return
	}
	rows := byNeutral[key]
	for i, row := range rows {
		if row != kept {
			continue
		}
		byNeutral[key] = append(rows[:i], rows[i+1:]...)
		if len(byNeutral[key]) == 0 {
			delete(byNeutral, key)
		}
		return
	}
}

// rememberKeptProbedRelease records a row the liveness rule promoted into a
// listed slot, so the neutral-key rule sees the probe evidence it now carries.
func rememberKeptProbedRelease(byNeutral map[string][]*models.MediaFile, f *models.MediaFile) {
	if f == nil || f.ProbeUpdatedAt == nil {
		return
	}
	if key := virtualNeutralReleaseKey(f); key != "" {
		byNeutral[key] = append(byNeutral[key], f)
	}
}

// virtualKeptDuplicateAction decides what a row naming an already-listed
// concrete provider candidate does to the survivor: replace it, be folded into
// it, be dropped, or fall through to the ordinary path.
//
// Liveness comes before probe evidence. Two rows naming one candidate are the
// same bytes, so the one that can play must be the one listed: a failed row
// never displaces a live one, whatever its probe evidence says. Between two live
// rows the probed copy wins, as before.
type virtualDuplicateAction int

const (
	// virtualDuplicateFallThrough leaves the row to the ordinary path (a
	// contradictory durable identity, or two probed rows the concrete id cannot
	// settle).
	virtualDuplicateFallThrough virtualDuplicateAction = iota
	virtualDuplicateReplace
	virtualDuplicateDrop
	virtualDuplicateFold
)

func virtualKeptDuplicateAction(kept, f *models.MediaFile) virtualDuplicateAction {
	if virtualConcreteRowsConflict(kept, f) {
		return virtualDuplicateFallThrough
	}
	switch {
	case virtualRowFailed(kept) && !virtualRowFailed(f):
		return virtualDuplicateReplace
	case virtualRowFailed(f) && !virtualRowFailed(kept):
		return virtualDuplicateDrop
	case f.ProbeUpdatedAt != nil && kept.ProbeUpdatedAt == nil:
		return virtualDuplicateReplace
	case f.ProbeUpdatedAt == nil:
		return virtualDuplicateFold
	}
	return virtualDuplicateFallThrough
}

// collapseDuplicateVirtualVersionFiles drops duplicate virtual catalog rows so
// one release lists once. Duplicate rows for a release share a candidate URI
// (and, for a neutral row, its provider-neutral key) and differ only by the
// catalog row id, so projecting each row would list the same release twice and
// let a later serve pick the wrong sibling row.
func collapseDuplicateVirtualVersionFiles(files []*models.MediaFile) []*models.MediaFile {
	if len(files) < 2 {
		return files
	}
	probedNeutral := make(map[string][]*models.MediaFile)
	for _, f := range files {
		// A failed row is not a probed copy an unprobed duplicate may be hidden
		// behind: the whole point of the collapse is to list a release once, and
		// the row that survives has to be the one that can play.
		if f == nil || f.ProbeUpdatedAt == nil || virtualRowFailed(f) {
			continue
		}
		if key := virtualNeutralReleaseKey(f); key != "" {
			probedNeutral[key] = append(probedNeutral[key], f)
		}
	}
	out := make([]*models.MediaFile, 0, len(files))
	keptProbedByNeutral := make(map[string][]*models.MediaFile)
	// keptConcrete points at the output slot already listing one concrete provider
	// candidate, so a later row naming the same candidate is folded into it instead
	// of listed again. Its declared tracks are unioned only when the survivor is
	// still unprobed; a probed survivor's inventory is the measurement.
	keptConcrete := make(map[string]int)
	seenExact := make(map[string]struct{})
	for _, f := range files {
		if f == nil {
			continue
		}
		concrete := virtualConcreteReleaseKey(f)
		if slot, ok := keptConcrete[concrete]; ok && concrete != "" {
			kept := out[slot]
			switch virtualKeptDuplicateAction(kept, f) {
			case virtualDuplicateReplace:
				// The survivor is the failed copy of these bytes. A live duplicate
				// takes the slot whatever its probe evidence: a dead row must never
				// keep a playable one off the list, and the compat filter drops a
				// candidate whose only surviving row is failed.
				forgetKeptProbedRelease(keptProbedByNeutral, kept)
				out[slot] = f
				rememberKeptProbedRelease(keptProbedByNeutral, f)
				continue
			case virtualDuplicateDrop:
				// A failed duplicate never displaces a live survivor: same
				// candidate, same bytes, and the survivor is the one that can play.
				continue
			case virtualDuplicateFold:
				// An unprobed duplicate of these bytes: fold it in. A probed
				// survivor already holds the measured inventory; an unprobed
				// survivor takes the union of the declarations.
				if kept.ProbeUpdatedAt == nil {
					out[slot] = virtualFileWithMergedDeclaredTracks(kept, f)
				}
				continue
			}
			// virtualDuplicateFallThrough: two probed rows naming one candidate
			// under different neutral paths, so the concrete id alone cannot
			// settle which inventory is the file's; keep both and let the
			// neutral-path rule below decide (it keeps them apart).
		}
		if f.ProbeUpdatedAt != nil {
			key := virtualNeutralReleaseKey(f)
			if key == "" {
				out = append(out, f)
				if concrete != "" {
					keptConcrete[concrete] = len(out) - 1
				}
				continue
			}
			if probedCollapsesAgainstProbedRelease(f, keptProbedByNeutral[key]) {
				continue
			}
			keptProbedByNeutral[key] = append(keptProbedByNeutral[key], f)
			out = append(out, f)
			if concrete != "" {
				keptConcrete[concrete] = len(out) - 1
			}
			continue
		}
		exact := virtualExactReleaseKey(f)
		if exact == "" {
			out = append(out, f)
			continue
		}
		if _, ok := seenExact[exact]; ok {
			continue
		}
		if unprobedCollapsesAgainstProbedRelease(f, probedNeutral[virtualNeutralReleaseKey(f)]) {
			continue
		}
		seenExact[exact] = struct{}{}
		out = append(out, f)
		if concrete != "" {
			keptConcrete[concrete] = len(out) - 1
		}
	}
	return out
}

// virtualConcreteRowsConflict reports whether two rows naming the same concrete
// provider candidate carry contradictory durable identities. The candidate id binds
// the bytes, so a stale declared size or an absent declaration is not a conflict; only
// a differing video hash or source GUID (both non-empty) is strong enough to keep two
// rows apart.
func virtualConcreteRowsConflict(a, b *models.MediaFile) bool {
	if a == nil || b == nil {
		return true
	}
	return providerIdentityTierConflicts(a.ProviderVideoHash, b.ProviderVideoHash) ||
		providerIdentityTierConflicts(a.ProviderGUID, b.ProviderGUID)
}

// virtualFileWithMergedDeclaredTracks returns base with the declared audio and
// subtitle inventory of duplicate folded in, deduplicated, for two unprobed rows of
// the same release. Neither row's declaration was enumerated, so either may name a
// track the other missed; listing the union keeps the menu honest without claiming a
// probe. A probed survivor never takes this path — its inventory is the measurement.
func virtualFileWithMergedDeclaredTracks(base, duplicate *models.MediaFile) *models.MediaFile {
	if base == nil || duplicate == nil {
		return base
	}
	merged := *base
	merged.AudioTracks = mergeDeclaredAudioTracksV3(base.AudioTracks, duplicate.AudioTracks)
	merged.SubtitleTracks = mergeDeclaredSubtitleTracksV3(base.SubtitleTracks, duplicate.SubtitleTracks)
	merged.ExternalSubtitles = mergeDeclaredExternalSubtitlesV3(base.ExternalSubtitles, duplicate.ExternalSubtitles)
	return &merged
}

// mergeDeclaredAudioTracksV3 appends tracks of duplicate that base does not already
// declare, comparing the fields a declaration actually carries.
func mergeDeclaredAudioTracksV3(base, duplicate []models.AudioTrack) []models.AudioTrack {
	out := append([]models.AudioTrack(nil), base...)
	for _, candidate := range duplicate {
		if slices.ContainsFunc(out, func(existing models.AudioTrack) bool {
			return existing.Index == candidate.Index && existing.Codec == candidate.Codec &&
				existing.Language == candidate.Language && existing.Channels == candidate.Channels
		}) {
			continue
		}
		out = append(out, candidate)
	}
	return out
}

// mergeDeclaredSubtitleTracksV3 appends subtitle tracks of duplicate that base does
// not already declare.
func mergeDeclaredSubtitleTracksV3(base, duplicate []models.SubtitleTrack) []models.SubtitleTrack {
	out := append([]models.SubtitleTrack(nil), base...)
	for _, candidate := range duplicate {
		if slices.ContainsFunc(out, func(existing models.SubtitleTrack) bool {
			return existing.Index == candidate.Index && existing.Codec == candidate.Codec &&
				existing.Language == candidate.Language && existing.Title == candidate.Title
		}) {
			continue
		}
		out = append(out, candidate)
	}
	return out
}

// mergeDeclaredExternalSubtitlesV3 appends external subtitle descriptors of
// duplicate that base does not already declare.
func mergeDeclaredExternalSubtitlesV3(base, duplicate []models.ExternalSubtitle) []models.ExternalSubtitle {
	out := append([]models.ExternalSubtitle(nil), base...)
	for _, candidate := range duplicate {
		if slices.ContainsFunc(out, func(existing models.ExternalSubtitle) bool {
			return existing.Path == candidate.Path && existing.Language == candidate.Language
		}) {
			continue
		}
		out = append(out, candidate)
	}
	return out
}

// probedCollapsesAgainstProbedRelease reports whether a probed virtual row is a
// renumbering duplicate of an already-kept probed row: same provider-neutral
// release, same declared size, and no conflicting durable provider identity. A
// distinct size or a conflicting identity tier is a genuine version and keeps
// the row.
func probedCollapsesAgainstProbedRelease(f *models.MediaFile, kept []*models.MediaFile) bool {
	if f == nil {
		return false
	}
	for _, k := range kept {
		if VirtualRowsShareRelease(f, k) {
			return true
		}
	}
	return false
}

// unprobedCollapsesAgainstProbedRelease reports whether an unprobed virtual
// row is positively the same release as one of the probed rows sharing its
// provider-neutral key. It refuses unless the two rows are a likely placeholder
// pair (the unprobed row's stored or provider-declared size is unknown, or
// matches) and carry no conflicting durable provider identity, so a concrete
// alternate release is never hidden.
func unprobedCollapsesAgainstProbedRelease(f *models.MediaFile, probed []*models.MediaFile) bool {
	if f == nil {
		return false
	}
	size := virtualDeclaredProviderSize(f)
	for _, p := range probed {
		if p == nil {
			continue
		}
		if size > 0 && size != virtualDeclaredProviderSize(p) {
			continue
		}
		if virtualProviderIdentityConflicts(f, p) {
			continue
		}
		return true
	}
	return false
}

// VirtualRowsShareRelease reports whether two virtual catalog rows represent the
// same release for version grouping. Unknown identity on one side is not a conflict;
// populated, differing identity tiers are kept separate.
func VirtualRowsShareRelease(a, b *models.MediaFile) bool {
	if a == nil || b == nil {
		return false
	}
	key := virtualNeutralReleaseKey(a)
	if key == "" || key != virtualNeutralReleaseKey(b) {
		return false
	}
	if virtualDeclaredProviderSize(a) != virtualDeclaredProviderSize(b) {
		return false
	}
	return !virtualProviderIdentityConflicts(a, b)
}

func virtualNeutralReleaseKey(f *models.MediaFile) string {
	if f == nil || (!strings.HasPrefix(f.FilePath, "virtual://") && !strings.EqualFold(f.Container, "virtual")) {
		return ""
	}
	return f.ContentID + "\x00" + neutralVirtualMediaPath(f.FilePath)
}

func virtualDeclaredProviderSize(f *models.MediaFile) int64 {
	if f == nil {
		return 0
	}
	if f.FileSize > 0 {
		return f.FileSize
	}
	return f.ProviderReleaseSize
}

func virtualProviderIdentityConflicts(a, b *models.MediaFile) bool {
	if a == nil || b == nil {
		return true
	}
	return providerIdentityTierConflicts(a.ProviderVideoHash, b.ProviderVideoHash) ||
		providerIdentityTierConflicts(a.ProviderGUID, b.ProviderGUID) ||
		providerIdentityTierConflicts(a.ProviderReleaseName, b.ProviderReleaseName) ||
		providerIdentityTierConflicts(a.ReleaseName, b.ReleaseName)
}

func providerIdentityTierConflicts(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && a != b
}
