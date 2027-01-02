package metadata

import (
	"strings"

	"golang.org/x/text/language"

	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/lang"
)

// savedLanguages are the languages a refresh saves the providers' titles and
// descriptions in. The zero value saves none.
type savedLanguages struct {
	all  bool
	tags map[string]struct{}
}

// SetSavedLanguages takes the metadata.saved_languages setting. Text already
// stored in a language that is no longer chosen stays.
func (s *MetadataService) SetSavedLanguages(setting string) {
	saved := &savedLanguages{all: setting == config.MetadataSavedLanguagesAll}
	if !saved.all {
		saved.tags = make(map[string]struct{})
		for tag := range strings.SplitSeq(setting, ",") {
			if tag = lang.TranslationTag(tag); tag != "" {
				saved.tags[tag] = struct{}{}
			}
		}
	}
	s.savedLanguages.Store(saved)
}

// titleLanguage splits a provider's tag into its language and whether it is
// the form the plain language means: no region, or the language's main one.
func titleLanguage(tag string) (base string, mainRegion bool) {
	parsed := language.Make(tag)
	parsedBase, _ := parsed.Base()
	base = parsedBase.String()
	if base == "nb" {
		// Profiles and libraries pick Bokmål as plain Norwegian.
		base = "no"
	}
	if !strings.Contains(tag, "-") {
		return base, true
	}
	region, _ := parsed.Region()
	main, _ := language.Make(base).Region()
	if base == "pt" {
		// Unicode's main region is Brazil. Providers and libraries use plain
		// "pt" for Portugal.
		main = language.MustParseRegion("PT")
	}
	return base, region == main
}
