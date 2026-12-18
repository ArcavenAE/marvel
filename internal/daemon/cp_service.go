package daemon

import (
	"errors"

	"github.com/arcavenae/marvel/internal/api"
)

// cpService runs the cp methods' calls: the guard's admission, the call slots
// (I6), the daily budget (I4) and the placement (O1, O2, O4).
type cpService struct {
	guard *cpGuard
	audit *cpAudit
	// hook is called at named points of a put, so a test can stop the call or
	// pause it there. A non-nil error ends the call at that point. Nil outside
	// tests.
	hook func(stage string) error
}

func newCPService(guard *cpGuard, audit *cpAudit) *cpService {
	return &cpService{guard: guard, audit: audit}
}

// Begin admits one call and takes a call slot. STUB for the red commit.
func (s *cpService) Begin(call cpCall) (*cpAdmission, func(), error) {
	adm, err := s.guard.Admit(call)
	return adm, func() {}, err
}

// Put places one file. STUB for the red commit.
func (s *cpService) Put(c caller, req api.FilePutRequest) (api.FilePutResult, error) {
	if s.guard == nil {
		return api.FilePutResult{}, nil
	}
	return api.FilePutResult{}, errors.New("file.put is not built")
}
