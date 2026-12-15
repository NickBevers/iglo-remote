// Package encode defines the media rules shared by Video tools and the remote encoder.
package encode

// LibraryFolders are the defaults requested by the arr and Jellyfin installers.
// deploy/storage.sh binds the share, but has no library folder list. Keep the
// worker and arr path mapping on this one Go definition.
var LibraryFolders = [...]string{"anime", "series", "movies", "anime-movies"}

const (
	Standard = "standard"
	High     = "high"
	Upscale  = "upscale"
	// ProfileTag marks an upscale even if the worker loses its cache.
	ProfileTag = "IGLO_PROFILE"
)

// ValidProfile accepts the two shrink profiles and Upscale.
func ValidProfile(p string) bool { return p == Standard || p == High || p == Upscale }
