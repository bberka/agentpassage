package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/pool"
	"github.com/bberka/agentpassage/internal/privacy"
	"github.com/bberka/agentpassage/internal/router"
	"github.com/bberka/agentpassage/internal/usage"
)

// applyRouteDefaults applies per-route DefaultEffort (including "off"/"none" to disable thinking)
// and optional SystemPrompt prepending.
func applyRouteDefaults(req backend.ChatRequest, rule config.RoutingRule) backend.ChatRequest {
	if def := strings.TrimSpace(rule.DefaultEffort); def != "" {
		lower := strings.ToLower(def)
		if lower == "off" || lower == "none" {
			req.ReasoningEffort = ""
		} else if req.ReasoningEffort == "" {
			req.ReasoningEffort = router.NormalizeEffort(def)
		}
	}
	if sp := strings.TrimSpace(rule.SystemPrompt); sp != "" {
		hasSame := len(req.Messages) > 0 && req.Messages[0].Role == "system" && strings.Contains(req.Messages[0].Content, sp)
		if !hasSame {
			msgs := make([]backend.Message, 0, len(req.Messages)+1)
			msgs = append(msgs, backend.Message{Role: "system", Content: sp})
			msgs = append(msgs, req.Messages...)
			req.Messages = msgs
		}
	}
	return req
}

// poolSelectRequest turns a resolved routing plan into a pool.SelectRequest.
// Live quota, usage limit, USD budget, and session wait context are attached
// by pool.Manager's SelectEnricher (enrichPoolSelectRequest) across Acquire,
// Preview, and Explain.
func (s *Server) poolSelectRequest(ctx context.Context, plan *router.Plan, sessionKey string, exclude map[string]bool) pool.SelectRequest {
	return pool.SelectRequest{
		RuleKey:                  plan.Rule.Pattern,
		Strategy:                 plan.Rule.Strategy,
		Backend:                  plan.Backend,
		UpstreamModel:            plan.UpstreamModel,
		CandidateIDs:             s.allowedCandidates(principalFromContext(ctx), plan.CandidateIDs),
		SessionKey:               sessionKey,
		SubscriptionWarningAcked: plan.Rule.SubscriptionWarningAcked,
		ExcludeIDs:               exclude,
		QuotaThresholdPct:        plan.Rule.QuotaThresholdPct,
	}
}

// enrichPoolSelectRequest is registered on pool.Manager via SetSelectEnricher
// so Acquire, Preview, and Explain all evaluate the same live quota, usage
// limit, 24h/30d USD budget, and session wait context.
func (s *Server) enrichPoolSelectRequest(req *pool.SelectRequest, now time.Time) {
	cfg := s.Config()
	if cfg == nil {
		return
	}
	req.WaitForResetWhenExhausted = cfg.Sessions.WaitForResetWhenExhausted

	if s.quota != nil && req.UpstreamModel != "" {
		candidate := make(map[string]bool, len(req.CandidateIDs))
		for _, id := range req.CandidateIDs {
			candidate[id] = true
		}
		used := make(map[string]float64, len(req.CandidateIDs))
		var resets map[string]time.Time
		var out map[string]time.Time
		rep := s.routingQuotaReport()
		for _, aq := range rep.Accounts {
			if !candidate[aq.AccountID] {
				continue
			}
			u := aq.UsageForModel(req.UpstreamModel, now)
			if u.HasData {
				used[aq.AccountID] = u.UsedPct
			}
			if !u.NextResetAt.IsZero() {
				if resets == nil {
					resets = make(map[string]time.Time)
				}
				resets[aq.AccountID] = u.NextResetAt
			}
			if u.Exhausted {
				if out == nil {
					out = make(map[string]time.Time)
				}
				out[aq.AccountID] = u.ResetsAt
			}
		}
		req.QuotaUsedPct = used
		req.QuotaResetsAt = resets
		req.QuotaExhausted = out
		if s.limits != nil {
			req.LimitReached = s.limitBlocks(cfg, rep, req.CandidateIDs, req.UpstreamModel, now)
		}
	}

	if s.usage != nil {
		needDay, needMonth := false, false
		for _, id := range req.CandidateIDs {
			if acct := cfg.FindAccount(id); acct != nil {
				if acct.DailyBudgetUSD > 0 {
					needDay = true
				}
				if acct.MonthlyBudgetUSD > 0 {
					needMonth = true
				}
			}
		}
		if needDay || needMonth {
			daySpend := make(map[string]float64)
			monthSpend := make(map[string]float64)
			if needDay {
				for _, au := range s.usage.SummaryPeriod("24h").ByAccount {
					daySpend[au.Account] = au.EstimatedCostUSD
				}
			}
			if needMonth {
				for _, au := range s.usage.SummaryPeriod("30d").ByAccount {
					monthSpend[au.Account] = au.EstimatedCostUSD
				}
			}
			exceeded := make(map[string]bool)
			for _, id := range req.CandidateIDs {
				acct := cfg.FindAccount(id)
				if acct == nil {
					continue
				}
				label := acct.Backend + "/" + acct.Name
				if acct.DailyBudgetUSD > 0 && daySpend[label] >= acct.DailyBudgetUSD {
					exceeded[id] = true
				}
				if acct.MonthlyBudgetUSD > 0 && monthSpend[label] >= acct.MonthlyBudgetUSD {
					exceeded[id] = true
				}
			}
			if len(exceeded) > 0 {
				req.BudgetExceededIDs = exceeded
			}
		}
	}
}

// StreamDirect executes a chat completion directly through the router, pool, and backend
// without an HTTP hop (used by the `apx acp` stdio bridge server).
func (s *Server) StreamDirect(ctx context.Context, req backend.ChatRequest, cb backend.StreamCallback) (string, error) {
	if resolved, _, ok := s.ResolveDecisionModel(req.Model, req); ok && resolved != "" {
		req.Model = resolved
	}
	primaryPlan, err := s.router.Resolve(req.Model)
	if err != nil {
		return "", err
	}
	if err := chatModelError(primaryPlan); err != nil {
		return "", err
	}
	start := time.Now()
	res, err := s.streamPlan(ctx, primaryPlan, "", req, cb)
	if res.account != "" && (err == nil || res.emitted) {
		status := http.StatusOK
		if err != nil {
			status = httpStatusFromError(err)
		}
		s.recordDirectUsage(res.model, res.account, res.backendID, status, start, req, res.usage, res.replyLen, res.accountSwitch)
	}
	return res.account, err
}

// streamAttempt carries the resolved route and account metadata for one
// upstream streaming attempt.
type streamAttempt struct {
	Account      config.AccountConfig
	AccountName  string
	UsedModel    string
	FallbackFrom string
}

// streamTurnOptions configures executeStream for a wire-format edge (ACP stdio,
// OpenAI SSE, Anthropic SSE, or /v1/responses).
type streamTurnOptions struct {
	PrimaryPlan          *router.Plan
	Project              string
	Principal            *authPrincipal // optional; defaults to principalFromContext(ctx)
	Req                  backend.ChatRequest
	PrivSess             *privacy.Session // already applied to Req
	AllowMidTurnContinue bool
	LogFallback          bool
	CheckPlan            func(plan *router.Plan) error // optional loop guard for fallback plans
	Committed            func() bool                   // optional; defaults to reply text emitted
	OnAttempt            func(attempt streamAttempt)   // optional; called before each attempt starts
	OnChunk              func(attempt streamAttempt, ch backend.StreamChunk) error
}

// accountSwitch describes whether a request switched from a previous account on
// the same conversation/session or failed over from another account in-turn.
type accountSwitch struct {
	Switched    bool
	PrevAccount string
}

func resolveAccountSwitch(acctName, pinnedPrev, firstAcctName string) accountSwitch {
	if pinnedPrev != "" && pinnedPrev != acctName {
		return accountSwitch{Switched: true, PrevAccount: pinnedPrev}
	}
	if firstAcctName != "" && firstAcctName != acctName {
		return accountSwitch{Switched: true, PrevAccount: firstAcctName}
	}
	return accountSwitch{}
}

// streamResult says which account and model served a turn.
type streamResult struct {
	attempt       streamAttempt
	account       string
	backendID     string
	model         string
	usage         *backend.Usage // nil when the account reported none
	replyLen      int
	emitted       bool // reply text reached the caller
	accountSwitch accountSwitch
}

// streamPlan streams one turn, failing over between accounts and fallback
// models. The caller records usage. The key in ctx, if any, limits the
// accounts and fallback models.
func (s *Server) streamPlan(ctx context.Context, primaryPlan *router.Plan, project string, req backend.ChatRequest, cb backend.StreamCallback) (streamResult, error) {
	privSess := s.newPrivacySession()
	req = applyPrivacyToRequest(privSess, req)

	res, err := s.executeStream(ctx, streamTurnOptions{
		PrimaryPlan:          primaryPlan,
		Project:              project,
		Req:                  req,
		PrivSess:             privSess,
		AllowMidTurnContinue: true,
		OnChunk: func(_ streamAttempt, ch backend.StreamChunk) error {
			return cb(ch)
		},
	})
	if err == nil {
		s.recordPrivacyHeader(nil, privSess, res.model)
	}
	return res, err
}

// executeStream runs one streaming turn across the model fallback chain and
// per-plan account pool, handling privacy stream restoration, mid-turn
// continuation stitching, and pool/limit bookkeeping. Wire-format edges
// (OpenAI SSE, Anthropic SSE, ACP stdio, /v1/responses) supply OnChunk and
// optional lifecycle hooks.
func (s *Server) executeStream(ctx context.Context, opts streamTurnOptions) (streamResult, error) {
	principal := opts.Principal
	if principal == nil {
		principal = principalFromContext(ctx)
	}
	chain := s.buildModelChain(opts.PrimaryPlan, opts.Project, principal)
	var lastErr error
	var last streamResult
	var emittedAny bool
	var endedWithNewline bool
	var needSep bool
	var totalReplyLen int
	var partialRaw strings.Builder
	var firstAcctName string
	var pinnedPrev string

	for planIdx, plan := range chain {
		if planIdx > 0 && opts.CheckPlan != nil {
			if err := opts.CheckPlan(plan); err != nil {
				continue
			}
		}
		fallbackFrom := ""
		if planIdx > 0 {
			fallbackFrom = opts.PrimaryPlan.RequestedModel
		}

		tried := make(map[string]bool)
		var planErr error

		for attemptIdx := 0; attemptIdx < max(len(plan.CandidateIDs), 1); attemptIdx++ {
			lease, err := s.pool.Acquire(s.poolSelectRequest(ctx, plan, opts.Req.SessionKey, tried))
			if err != nil {
				if pinnedPrev == "" && opts.Req.SessionKey != "" {
					pinnedPrev = s.pool.PinnedAccountName(opts.Req.SessionKey, plan.CandidateIDs)
				}
				if planErr == nil {
					planErr = err
				}
				break
			}

			acct := lease.Account
			acctName := acct.Backend + "/" + acct.Name
			if firstAcctName == "" {
				firstAcctName = acctName
			}
			if pinnedPrev == "" && lease.PrevAccount != "" {
				pinnedPrev = lease.PrevAccount
			}
			attempt := streamAttempt{
				Account:      acct,
				AccountName:  acctName,
				UsedModel:    plan.RequestedModel,
				FallbackFrom: fallbackFrom,
			}
			last = streamResult{
				attempt:       attempt,
				account:       acctName,
				backendID:     acct.Backend,
				model:         plan.RequestedModel,
				accountSwitch: resolveAccountSwitch(acctName, pinnedPrev, firstAcctName),
			}
			tried[acct.ID] = true

			if opts.OnAttempt != nil {
				opts.OnAttempt(attempt)
			}

			emittedToolCalls := false
			var reported *backend.Usage
			deltaRestorer := opts.PrivSess.NewStreamRestorer()
			reasonRestorer := opts.PrivSess.NewStreamRestorer()
			wrapped := func(ch backend.StreamChunk) error {
				rawDelta := ch.Delta
				ch.Delta = deltaRestorer.Push(ch.Delta)
				ch.Reasoning = reasonRestorer.Push(ch.Reasoning)
				if ch.FinishReason != "" {
					ch.Delta += deltaRestorer.Flush()
					ch.Reasoning += reasonRestorer.Flush()
				}
				if len(ch.ToolCalls) > 0 {
					emittedToolCalls = true
				}
				if rawDelta != "" {
					partialRaw.WriteString(rawDelta)
				}
				if ch.Delta != "" {
					if needSep {
						if !endedWithNewline && !strings.HasPrefix(ch.Delta, "\n") {
							ch.Delta = "\n\n" + ch.Delta
						}
						needSep = false
					}
					endedWithNewline = strings.HasSuffix(ch.Delta, "\n")
					emittedAny = true
					totalReplyLen += len(ch.Delta)
				}
				if ch.Usage != nil {
					u := *ch.Usage
					reported = &u
				}
				if ch.Delta == "" && ch.Reasoning == "" && len(ch.RawACPUpdate) == 0 && len(ch.ToolCalls) == 0 && ch.FinishReason == "" && ch.Usage == nil {
					return nil
				}
				return opts.OnChunk(attempt, ch)
			}

			acctReq := applyRouteDefaults(opts.Req, plan.Rule)
			acctReq.Model = plan.RequestedModel
			acctReq.UpstreamModel = router.ResolveAccountEffortModel(acct, plan.UpstreamModel, acctReq.ReasoningEffort)
			if opts.AllowMidTurnContinue && partialRaw.Len() > 0 {
				acctReq.PartialReply = partialRaw.String()
				if acct.Kind != config.KindACP && acct.Kind != config.KindCLI {
					msgs := make([]backend.Message, 0, len(acctReq.Messages)+2)
					msgs = append(msgs, acctReq.Messages...)
					msgs = append(msgs,
						backend.Message{Role: "assistant", Content: acctReq.PartialReply},
						backend.Message{Role: "user", Content: backend.MidTurnContinuePrompt},
					)
					acctReq.Messages = msgs
				}
			}

			callStart := time.Now()
			endAct := s.beginLimitActivity(acct.ID, acctReq.UpstreamModel)
			streamErr := s.backendFor(acct.Kind).Stream(ctx, acct, acctReq, wrapped)
			endAct()
			lease.Release()

			if streamErr == nil {
				if td, tr := deltaRestorer.Flush(), reasonRestorer.Flush(); td != "" || tr != "" {
					if td != "" {
						if needSep && !endedWithNewline && !strings.HasPrefix(td, "\n") {
							td = "\n\n" + td
						}
						needSep = false
						endedWithNewline = strings.HasSuffix(td, "\n")
						emittedAny = true
						totalReplyLen += len(td)
					}
					_ = opts.OnChunk(attempt, backend.StreamChunk{Delta: td, Reasoning: tr})
				}
				s.pool.RecordSuccess(acct.ID)
				s.pool.PinSession(opts.Req.SessionKey, acct.ID)
				s.pool.RecordLatency(acct.ID, time.Since(callStart).Milliseconds())
				last.usage, last.replyLen, last.emitted = reported, totalReplyLen, emittedAny
				return last, nil
			}

			planErr = streamErr
			lastErr = streamErr
			allowFailover := s.recordFailure(ctx, acct.ID, plan, streamErr)
			committed := emittedAny
			if opts.Committed != nil {
				committed = opts.Committed()
			}
			canMidTurnContinue := opts.AllowMidTurnContinue && allowFailover && !emittedToolCalls && isRateLimitError(streamErr)
			if committed && !canMidTurnContinue {
				last.usage, last.replyLen, last.emitted = reported, totalReplyLen, emittedAny
				return last, streamErr
			}
			if !allowFailover {
				break
			}
			if emittedAny {
				if td := deltaRestorer.Flush(); td != "" {
					endedWithNewline = strings.HasSuffix(td, "\n")
					totalReplyLen += len(td)
					_ = opts.OnChunk(attempt, backend.StreamChunk{Delta: td})
				}
				needSep = true
				if s.logs != nil {
					s.logs.Info("router", fmt.Sprintf("mid-turn quota limit on %s (%s); continuing on next account", acctName, plan.RequestedModel))
				}
			} else {
				partialRaw.Reset()
			}
		}

		if planErr != nil {
			lastErr = planErr
		}
		if ctx.Err() != nil || !shouldFallbackModel(lastErr, opts.PrimaryPlan.Rule) {
			break
		}
		if opts.LogFallback && planIdx+1 < len(chain) && s.logs != nil {
			s.logs.Warn("fallback", fmt.Sprintf("stream model %s failed (%s); falling back to %s", plan.RequestedModel, classifyFallbackKind(lastErr), chain[planIdx+1].RequestedModel))
		}
	}

	if lastErr == nil {
		lastErr = pool.ErrNoAvailableAccount
	}
	last.replyLen = totalReplyLen
	last.emitted = emittedAny
	return last, lastErr
}

func isRateLimitError(err error) bool {
	be, ok := backend.AsBackendError(err)
	return ok && be.Kind == backend.ErrKindRateLimit
}

// recordDirectUsage logs a turn that did not come over HTTP (`apx acp`). When
// the agent reports no token counts they are estimated from the newest user
// message and the reply, which leaves out the agent's own context.
func (s *Server) recordDirectUsage(model, acct, backendID string, status int, start time.Time, req backend.ChatRequest, reported *backend.Usage, replyLen int, sw accountSwitch) {
	if s.usage == nil {
		return
	}
	var u backend.Usage
	estimated := reported == nil
	if estimated {
		u.PromptTokens = usage.EstimateTokens(backend.FormatPrompt(req.Messages, true))
		u.CompletionTokens = (replyLen + 3) / 4
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	} else {
		u = *reported
	}
	s.usage.Record(usage.Record{
		Time:             time.Now(),
		Account:          acct,
		Backend:          backendID,
		Model:            model,
		Endpoint:         "acp",
		Project:          projectFromCwd(req.Cwd),
		Status:           status,
		DurationMs:       time.Since(start).Milliseconds(),
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
		Estimated:        estimated,
		AccountSwitched:  sw.Switched,
		PrevAccount:      sw.PrevAccount,
	})
}
