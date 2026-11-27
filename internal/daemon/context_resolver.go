package daemon

import (
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/usage"
)

// NewContextLimitResolveFunc is the window resolver the daemon installs on its
// store: a heartbeat's window goes through the ladder resolver holds, the one
// the usage accountant reads. It is exported so a test outside this package can
// resolve a reading as the daemon does.
func NewContextLimitResolveFunc(resolver *usage.Resolver) api.ContextLimitResolveFunc {
	return func(workspace, harness, model string, args []string, manifestLimit, feedLimit int, redirection api.BackendRedirection) (int, string) {
		limit, src, _ := resolver.Resolve(usage.Request{
			Workspace:     workspace,
			Harness:       harness,
			StreamModel:   model,
			RuntimeArgs:   args,
			ManifestLimit: manifestLimit,
			FeedLimit:     feedLimit,
			Redirection:   redirection,
		})
		return limit, string(src)
	}
}
