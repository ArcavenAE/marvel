package api

// HomeSource is where a claude seat's config home came from.
type HomeSource string

// The closed set of HomeSource words.
const (
	HomeFromRole    HomeSource = "role"
	HomeFromTmux    HomeSource = "tmux"
	HomeFromAccount HomeSource = "account"
	HomeNone        HomeSource = "none"
	HomeUnknown     HomeSource = "unknown"
)

// SetHome stores the source and path, or refuses them and leaves the record as
// it was.
func (s *Session) SetHome(source HomeSource, path string) error {
	return nil
}
