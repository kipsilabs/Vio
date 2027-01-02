package metadata

// LocalizedDescription is an overview and tagline in one language. Either can
// be empty.
type LocalizedDescription struct {
	Overview, Tagline string
	Language          string
}
