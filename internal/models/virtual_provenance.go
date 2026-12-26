package models

// VirtualProvenance is the explicit origin discriminator for virtual media.
// It answers "which subsystem owns this virtual row" without redefining
// owner zero: zero still means local (see MediaFile.VirtualOwnerInstallationID),
// and the legacy-0-vs-NULL ambiguity stays with VirtualOwnerInstallationSet.
// The zero value ("") means legacy/unknown and follows the pre-existing plugin
// path; only the core dispatch fails closed on unknown/inconsistent provenance.
type VirtualProvenance string

const (
	VirtualProvenanceLocal  VirtualProvenance = "local"
	VirtualProvenanceCore   VirtualProvenance = "core"
	VirtualProvenancePlugin VirtualProvenance = "plugin"
)
