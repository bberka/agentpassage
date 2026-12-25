package gateway

import (
	"context"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

// PrepareAgentSession opens the session an `apx acp` conversation's next turn
// would use, when an ACP account would serve it. req.Messages is the
// conversation so far, which decides whether a stored agent session still
// fits. It sends no prompt and counts no request. The auto router's model is
// skipped: it is chosen from the prompt.
func (s *Server) PrepareAgentSession(ctx context.Context, req backend.ChatRequest) error {
	if _, _, auto := s.ResolveDecisionModel(req.Model, req); !auto {
		plan, err := s.router.Resolve(req.Model)
		if err != nil {
			return err
		}
		if err := chatModelError(plan); err != nil {
			return err
		}
		acct, ok := s.pool.Preview(s.poolSelectRequest(ctx, plan, req.SessionKey, nil))
		if ok && acct.Kind == config.KindACP {
			// Redacted as a turn's messages are, because a stored session's
			// history was summed over those.
			req = applyPrivacyToRequest(s.newPrivacySession(), req)
			req = applyRouteDefaults(req, plan.Rule)
			req.Model = plan.RequestedModel
			req.UpstreamModel = router.ResolveAccountEffortModel(acct, plan.UpstreamModel, req.ReasoningEffort)
			return s.acpBE.Prepare(ctx, acct, req)
		}
	}
	s.acpBE.DropPrepared(req.SessionKey, "")
	return nil
}

// DropAgentSession closes any cached upstream agent session for sessionKey so
// the next turn starts a fresh upstream context (used after synthetic /compact).
func (s *Server) DropAgentSession(sessionKey string) {
	if sessionKey == "" {
		return
	}
	s.acpBE.DropSession(sessionKey)
}
