package session

import (
	"log"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/runtime"
)

// elsewhereDetail is what an elsewhere outcome means, in the record's words.
const elsewhereDetail = "any preparation of this harness happens outside the bootstrap; whether it worked is not recorded here"

// bootstrapRecord is the session's record of a bootstrap result.
func (m *Manager) bootstrapRecord(res runtime.BootstrapResult) *api.SessionBootstrap {
	rec := &api.SessionBootstrap{
		Outcome:       res.Outcome,
		Steps:         res.Steps,
		Lost:          res.Lost,
		LaunchedAt:    m.now().UTC(),
		MarvelVersion: buildversion.Version(),
	}
	if res.Outcome == runtime.OutcomeElsewhere {
		rec.Detail = elsewhereDetail
	}
	return rec
}

// noteAdoptedBootstrap records that an adopted pane's launch is unknown, where
// the session holds no record of it. An adopted pane runs no bootstrap.
func (m *Manager) noteAdoptedBootstrap(key string) {
	err := m.store.UpdateSession(key, func(s *api.Session) error {
		if s.Bootstrap == nil {
			s.Bootstrap = &api.SessionBootstrap{Outcome: api.BootstrapUnknown, Detail: "adopted, outcome unknown"}
		}
		return nil
	})
	if err != nil {
		log.Printf("session %s: record of the adopted bootstrap: %v", key, err)
	}
}
