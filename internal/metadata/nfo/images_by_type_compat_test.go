package nfo

import "github.com/Silo-Server/silo-server/internal/metadata"

func imagesByType(images []metadata.RemoteImage) map[metadata.ImageType]metadata.RemoteImage {
	out := make(map[metadata.ImageType]metadata.RemoteImage, len(images))
	for _, img := range images {
		if _, ok := out[img.Type]; !ok {
			out[img.Type] = img
		}
	}
	return out
}
