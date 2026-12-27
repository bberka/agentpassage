package router

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/bberka/agentpassage/internal/config"
)

type ModelEntry struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name,omitempty"`
	CustomName  bool     `json:"custom_name,omitempty"` // DisplayName was set by the user
	Alias       string   `json:"alias,omitempty"`
	Backend     string   `json:"backend"`
	AccountID   string   `json:"account_id,omitempty"` // non-empty for manual or prefixed entries
	AccountName string   `json:"account_name,omitempty"`
	Upstream    string   `json:"upstream"`
	Kind        string   `json:"kind"`                 // "acp" or "api_key"
	ModelType   string   `json:"model_type,omitempty"` // "image" or "embedding"; omitted for chat
	Hidden      bool     `json:"hidden,omitempty"`
	Prefixed    bool     `json:"prefixed,omitempty"`
	AccountIDs  []string `json:"account_ids,omitempty"`
	Efforts     []string `json:"efforts,omitempty"` // supported thinking/effort levels (e.g. low, medium, high, xhigh)

	// legacyID is the provider-prefixed form of a pooled ID that was shortened
	// because the agent's own model ID already starts with the provider
	// (OpenCode's "opencode/beam-free" was listed as "opencode/opencode/beam-free").
	// Settings saved under it still apply, and it still routes.
	legacyID string
}

// IsImage reports whether this catalog entry makes images instead of chatting.
func (m ModelEntry) IsImage() bool {
	return m.ModelType == config.ModelTypeImage
}

// IsEmbedding reports whether this catalog entry turns text into vectors
// instead of chatting.
func (m ModelEntry) IsEmbedding() bool {
	return m.ModelType == config.ModelTypeEmbedding
}

type Plan struct {
	RequestedModel  string
	CanonicalModel  string
	UpstreamModel   string
	ReasoningEffort string
	Backend         string
	Project         string
	Rule            config.RoutingRule
	CandidateIDs    []string
	IsManual        bool
	// Embedding marks a plan that targets an embedding model, whether its name
	// says so or its account's model list typed it as one.
	Embedding bool
}

// IsImage reports whether this plan targets a model that makes images.
func (p *Plan) IsImage() bool {
	return p != nil && config.IsImageModel(p.Backend, p.UpstreamModel)
}

// IsEmbedding reports whether this plan targets an embedding model.
func (p *Plan) IsEmbedding() bool {
	return p != nil && p.Embedding
}

type Router struct {
	mu  sync.RWMutex
	cfg *config.Config
}

func New(cfg *config.Config) *Router {
	return &Router{cfg: cfg}
}

func (r *Router) UpdateConfig(cfg *config.Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
}

// ListModels builds the exposed model catalog according to cfg.Catalog.EffectiveMode():
//   - "provider" (default): <provider>/<model> only (never merges across providers, no bare trimmed names)
//   - "provider+account":   <provider>/<model> AND <provider>/<account>/<model> (no bare trimmed names)
//   - "account":            <provider>/<account>/<model> only (every provider & account individually)
//   - "bare":               legacy unambiguous bare <model> (falls back to <provider>/<model> on collision)
//
// Accounts with ExposeMode "prefix" or "both" also emit <prefix><model>, plus aliases from config.Models.
func (r *Router) ListModels(includeHidden bool) []ModelEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()

	overrides := make(map[string]config.ModelOverride, len(r.cfg.Models))
	for _, ov := range r.cfg.Models {
		overrides[ov.ID] = ov
	}

	catalogMode := r.cfg.Catalog.EffectiveMode()
	emitProvider := catalogMode == config.CatalogModeProvider || catalogMode == config.CatalogModeProviderAccount || catalogMode == config.CatalogModeBare
	emitDirect := catalogMode == config.CatalogModeProviderAccount || catalogMode == config.CatalogModeAccount
	emitBare := catalogMode == config.CatalogModeBare

	pooled := make(map[string]*ModelEntry)
	bare := make(map[string]*ModelEntry)
	bareBackends := make(map[string]map[string]bool)
	var direct []ModelEntry
	seenDirect := make(map[string]bool)

	for _, acct := range r.cfg.Accounts {
		if !acct.Enabled {
			continue
		}
		rawModels := acct.Models
		if len(rawModels) == 0 && acct.Kind == config.KindACP {
			rawModels = []string{"default"}
		}
		models := rawModels
		var effortsByBase map[string][]string
		if !r.cfg.Catalog.ShowEffortVariants {
			models, effortsByBase = GroupEffortVariants(rawModels)
		}
		mode := acct.ExposeMode
		if mode == "" {
			mode = config.ExposePool
		}

		for _, m := range models {
			m = strings.TrimSpace(m)
			if m == "" {
				continue
			}
			efforts := effortsByBase[m]
			if len(acct.ModelEfforts) > 0 {
				if me := acct.ModelEfforts[m]; len(me) > 0 {
					efforts = mergeEfforts(efforts, me)
				} else if len(efforts) == 0 && len(effortsByBase) == 0 {
					if def := acct.ModelEfforts["*"]; len(def) > 0 {
						efforts = mergeEfforts(efforts, def)
					}
				}
			}
			if c := acct.CustomEffortsFor(m); len(c) > 0 {
				efforts = append([]string(nil), c...)
			}
			label := resolveAccountModelLabel(acct, m, len(efforts) > 0)
			hideAlias := acct.IsLabelAlias(m)

			if mode == config.ExposePool || mode == config.ExposeBoth {
				if emitProvider {
					poolID, legacy := providerModelID(acct.Backend, m)
					if entry, ok := pooled[poolID]; ok {
						entry.AccountIDs = append(entry.AccountIDs, acct.ID)
						entry.Efforts = mergeEfforts(entry.Efforts, efforts)
						entry.Hidden = entry.Hidden && hideAlias
						if entry.DisplayName == "" && label != "" {
							entry.DisplayName = label
						}
					} else {
						pooled[poolID] = &ModelEntry{
							ID:          poolID,
							DisplayName: label,
							Backend:     acct.Backend,
							Upstream:    m,
							Kind:        acct.Kind,
							AccountIDs:  []string{acct.ID},
							Efforts:     append([]string(nil), efforts...),
							Hidden:      hideAlias,
							legacyID:    legacy,
						}
					}
				}

				if emitBare && m != "default" && !strings.Contains(m, "/") {
					if bareBackends[m] == nil {
						bareBackends[m] = make(map[string]bool)
					}
					bareBackends[m][acct.Backend] = true
					if entry, ok := bare[m]; ok {
						entry.AccountIDs = append(entry.AccountIDs, acct.ID)
						entry.Efforts = mergeEfforts(entry.Efforts, efforts)
						entry.Hidden = entry.Hidden && hideAlias
						if entry.DisplayName == "" && label != "" {
							entry.DisplayName = label
						}
					} else {
						bare[m] = &ModelEntry{
							ID:          m,
							DisplayName: label,
							Backend:     acct.Backend,
							Upstream:    m,
							Kind:        acct.Kind,
							AccountIDs:  []string{acct.ID},
							Efforts:     append([]string(nil), efforts...),
							Hidden:      hideAlias,
						}
					}
				}

				if emitDirect {
					manualID := acct.Backend + "/" + acct.Name + "/" + m
					if !seenDirect[manualID] {
						seenDirect[manualID] = true
						direct = append(direct, ModelEntry{
							ID:          manualID,
							DisplayName: label,
							Backend:     acct.Backend,
							AccountID:   acct.ID,
							AccountName: acct.Name,
							Upstream:    m,
							Kind:        acct.Kind,
							AccountIDs:  []string{acct.ID},
							Efforts:     append([]string(nil), efforts...),
							Hidden:      hideAlias,
						})
					}
				}
			}

			if mode == config.ExposePrefix || mode == config.ExposeBoth {
				prefID := acct.EffectivePrefix() + m
				if !seenDirect[prefID] {
					seenDirect[prefID] = true
					direct = append(direct, ModelEntry{
						ID:          prefID,
						DisplayName: label,
						Backend:     acct.Backend,
						AccountID:   acct.ID,
						AccountName: acct.Name,
						Upstream:    m,
						Kind:        acct.Kind,
						Prefixed:    true,
						AccountIDs:  []string{acct.ID},
						Efforts:     append([]string(nil), efforts...),
						Hidden:      hideAlias,
					})
				}
			}
		}
	}

	var all []ModelEntry
	bareExposed := make(map[string]bool)
	if emitBare {
		for m, e := range bare {
			if len(bareBackends[m]) == 1 && !seenDirect[m] {
				bareExposed[m] = true
				all = append(all, *e)
			}
		}
	}
	for _, e := range pooled {
		if emitBare && bareExposed[e.Upstream] {
			continue
		}
		all = append(all, *e)
	}
	all = append(all, direct...)

	out := make([]ModelEntry, 0, len(all))
	for _, e := range all {
		if config.IsImageModel(e.Backend, e.Upstream) {
			e.ModelType = config.ModelTypeImage
		} else if r.isEmbeddingEntryLocked(e) {
			e.ModelType = config.ModelTypeEmbedding
		}
		ov, ok := overrides[e.ID]
		if !ok && e.legacyID != "" {
			ov, ok = overrides[e.legacyID]
		}
		if ok {
			if ov.DisplayName != "" {
				e.DisplayName = ov.DisplayName
				e.CustomName = true
			}
			e.Alias = ov.Alias
			e.Hidden = ov.Hidden
		}
		if e.Hidden && !includeHidden {
			continue
		}
		out = append(out, e)
		if e.Alias != "" && (!e.Hidden || includeHidden) {
			aliasEntry := e
			aliasEntry.ID = e.Alias
			aliasEntry.Alias = ""
			// An alias is shown under the same name as the model it points to.
			aliasEntry.DisplayName, aliasEntry.CustomName = Label(e), true
			out = append(out, aliasEntry)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// providerModelID returns the listed ID for an agent model and the provider-prefixed
// ID it had before. The provider segment is not repeated when the agent's model ID
// already starts with it: "opencode" + "opencode/beam-free" lists as "opencode/beam-free".
func providerModelID(backend, model string) (id, legacy string) {
	legacy = backend + "/" + model
	if strings.HasPrefix(model, backend+"/") {
		return model, legacy
	}
	return legacy, ""
}

// PooledModelID returns the ID a pooled agent model is listed under. Settings
// and requests written for the old doubled form still apply; see ListedModelID.
func PooledModelID(backend, model string) string {
	id, _ := providerModelID(backend, model)
	return id
}

// ListedModelID maps the old doubled form of a shortened pooled model
// ("opencode/opencode/beam-free") to the ID it is listed under. Other IDs come
// back unchanged. Hosts that saved the old form use this to show the current
// model without a second row for it.
func (r *Router) ListedModelID(requested string) string {
	for _, m := range r.ListModels(true) {
		if m.legacyID != "" && m.legacyID == requested {
			return m.ID
		}
	}
	return requested
}

// ListChatModels returns the catalog without image or embedding models.
// Anything that offers models for chat lists these.
func (r *Router) ListChatModels(includeHidden bool) []ModelEntry {
	return slices.DeleteFunc(r.ListModels(includeHidden), func(m ModelEntry) bool {
		return m.IsImage() || m.IsEmbedding()
	})
}

// ListImageModels returns only the image models of the catalog.
func (r *Router) ListImageModels(includeHidden bool) []ModelEntry {
	return slices.DeleteFunc(r.ListModels(includeHidden), func(m ModelEntry) bool { return !m.IsImage() })
}

// ListEmbeddingModels returns only the embedding models of the catalog.
func (r *Router) ListEmbeddingModels(includeHidden bool) []ModelEntry {
	return slices.DeleteFunc(r.ListModels(includeHidden), func(m ModelEntry) bool { return !m.IsEmbedding() })
}

// isEmbeddingEntryLocked reports whether an entry turns text into vectors: its
// name says so, or one of the accounts serving it typed it as an embedding
// model in its provider's list.
func (r *Router) isEmbeddingEntryLocked(e ModelEntry) bool {
	if config.IsEmbeddingModel(e.Backend, e.Upstream) {
		return true
	}
	for _, id := range e.AccountIDs {
		if acct := r.cfg.FindAccount(id); acct != nil && acct.ModelMeta[e.Upstream].Embedding {
			return true
		}
	}
	return false
}

func resolveAccountModelLabel(acct config.AccountConfig, modelID string, collapsedEfforts bool) string {
	if len(acct.ModelLabels) == 0 {
		return ""
	}
	if lbl := strings.TrimSpace(acct.ModelLabels[modelID]); lbl != "" {
		if collapsedEfforts {
			return stripEffortParenthetical(lbl)
		}
		return lbl
	}
	if collapsedEfforts {
		for _, eff := range []string{"high", "medium", "low", "xhigh", "max", "ultra", "persistent"} {
			for _, cand := range []string{modelID + "-" + eff, modelID + "[" + eff + "]"} {
				if lbl := strings.TrimSpace(acct.ModelLabels[cand]); lbl != "" {
					return stripEffortParenthetical(lbl)
				}
			}
		}
	}
	return ""
}

func stripEffortParenthetical(label string) string {
	for _, suf := range []string{" (Low)", " (Medium)", " (High)", " (XHigh)", " (Max)", " (Ultra)", " (Persistent)", " (low)", " (medium)", " (high)", " (xhigh)", " (max)", " (ultra)", " (persistent)"} {
		if before, ok := strings.CutSuffix(label, suf); ok {
			return strings.TrimSpace(before)
		}
	}
	return label
}

// Resolve maps a requested model name to a routing plan and ordered candidate account IDs.
func (r *Router) Resolve(requested string) (*Plan, error) {
	return r.ResolveForProject(requested, "")
}

// ResolveForProject maps a requested model name and optional project identifier to a routing plan.
// Project-scoped routing rules take priority over global rules when the project matches.
func (r *Router) ResolveForProject(requested, project string) (*Plan, error) {
	plan, err := r.resolveForProjectLocked(requested, project)
	if err != nil {
		return nil, err
	}
	r.mu.RLock()
	plan.Embedding = r.isEmbeddingPlanLocked(plan)
	r.mu.RUnlock()
	return plan, nil
}

// isEmbeddingPlanLocked reports whether a resolved plan targets an embedding
// model. Plans don't carry the model list's type, so this reads the accounts
// the plan may use.
func (r *Router) isEmbeddingPlanLocked(p *Plan) bool {
	if config.IsEmbeddingModel(p.Backend, p.UpstreamModel) {
		return true
	}
	for _, id := range p.CandidateIDs {
		if acct := r.cfg.FindAccount(id); acct != nil && acct.ModelMeta[p.UpstreamModel].Embedding {
			return true
		}
	}
	return false
}

func (r *Router) resolveForProjectLocked(requested, project string) (*Plan, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	requested = strings.TrimSpace(requested)
	project = strings.TrimSpace(project)
	if requested == "" {
		return nil, fmt.Errorf("model is required")
	}

	// 1. Expand alias or display name override.
	canonical := requested
	for _, ov := range r.cfg.Models {
		if ov.Alias != "" && ov.Alias == requested {
			canonical = ov.ID
			break
		}
		if ov.DisplayName != "" && ov.DisplayName == requested {
			canonical = ov.ID
			break
		}
	}

	// 2. Check prefixed account model form: <prefix><model> (e.g. "a-gemini-4-neon")
	for i := range r.cfg.Accounts {
		a := &r.cfg.Accounts[i]
		if !a.Enabled {
			continue
		}
		if a.ExposeMode != config.ExposePrefix && a.ExposeMode != config.ExposeBoth {
			continue
		}
		pref := a.EffectivePrefix()
		if upstream, ok := strings.CutPrefix(canonical, pref); pref != "" && ok && upstream != "" {
			return &Plan{
				RequestedModel: requested,
				CanonicalModel: canonical,
				UpstreamModel:  upstream,
				Backend:        a.Backend,
				Rule: config.RoutingRule{
					Pattern:  canonical,
					Accounts: []string{a.ID},
					Strategy: config.StrategyManual,
				},
				CandidateIDs: []string{a.ID},
				IsManual:     true,
			}, nil
		}
	}

	// 3. Check explicit manual form: <backend>/<account>/<model...>
	parts := strings.SplitN(canonical, "/", 3)
	if len(parts) == 3 {
		backendID, acctName, upstream := parts[0], parts[1], parts[2]
		for _, a := range r.cfg.Accounts {
			if a.Enabled && a.Backend == backendID && (a.Name == acctName || a.ID == acctName) {
				return &Plan{
					RequestedModel: requested,
					CanonicalModel: canonical,
					UpstreamModel:  upstream,
					Backend:        backendID,
					Rule: config.RoutingRule{
						Pattern:  canonical,
						Accounts: []string{a.ID},
						Strategy: config.StrategyManual,
					},
					CandidateIDs: []string{a.ID},
					IsManual:     true,
				}, nil
			}
		}
	}

	// 4. Check <backend>/<model...> form.
	if len(parts) >= 2 {
		backendID := parts[0]
		upstream := strings.Join(parts[1:], "/")
		matchedAccounts, upstreamModel, exact := r.accountsForBackendLocked(backendID, upstream)
		if !exact {
			if acct := r.switchedOffLocked(backendID, upstream); acct != nil {
				return nil, fmt.Errorf("model %q is switched off on account %q (turn it on in the Models screen)", requested, acct.Name)
			}
		}
		if len(matchedAccounts) > 0 {
			rule := r.matchRuleLocked(canonical, backendID, project, matchedAccounts)
			candidates := r.orderCandidatesLocked(rule, matchedAccounts)
			return &Plan{
				RequestedModel: requested,
				CanonicalModel: canonical,
				UpstreamModel:  upstreamModel,
				Backend:        backendID,
				Project:        project,
				Rule:           rule,
				CandidateIDs:   candidates,
			}, nil
		}
	}

	// 5. Fallback: match bare model name (e.g. "gemini-4-neon") across accounts exposing it in pool/both mode.
	var matched []*config.AccountConfig
	for i := range r.cfg.Accounts {
		a := &r.cfg.Accounts[i]
		if !a.Enabled {
			continue
		}
		if a.ExposeMode == config.ExposePrefix {
			continue
		}
		found := false
		for _, m := range a.Models {
			if m == canonical {
				found = true
				break
			}
			// Also match collapsed base model when only effort variants were listed.
			if base, eff, _ := SplitModelEffort(m); eff != "" && base == canonical {
				found = true
				break
			}
		}
		if found {
			matched = append(matched, a)
		}
	}
	if len(matched) > 0 {
		rule := r.matchRuleLocked(canonical, matched[0].Backend, project, matched)
		candidates := r.orderCandidatesLocked(rule, matched)
		return &Plan{
			RequestedModel: requested,
			CanonicalModel: canonical,
			UpstreamModel:  canonical,
			Backend:        matched[0].Backend,
			Project:        project,
			Rule:           rule,
			CandidateIDs:   candidates,
		}, nil
	}

	return nil, fmt.Errorf("unknown model %q (check /v1/models or add an account)", requested)
}

// accountsForBackendLocked returns the enabled accounts that serve a
// <backend>/<upstream> request, the upstream model ID they expect, and whether
// an account lists that model. The request may also name a listed short ID, so
// "<backend>/<upstream>" is tried after "<upstream>". Without an exact match it
// falls back to every account of the backend and passes the upstream through.
func (r *Router) accountsForBackendLocked(backendID, upstream string) ([]*config.AccountConfig, string, bool) {
	for _, id := range []string{upstream, backendID + "/" + upstream} {
		var exact []*config.AccountConfig
		for i := range r.cfg.Accounts {
			a := &r.cfg.Accounts[i]
			if a.Enabled && a.Backend == backendID && slices.Contains(a.Models, id) {
				exact = append(exact, a)
			}
		}
		if len(exact) > 0 {
			return exact, id, true
		}
	}
	var anyInBackend []*config.AccountConfig
	for i := range r.cfg.Accounts {
		a := &r.cfg.Accounts[i]
		if a.Enabled && a.Backend == backendID {
			anyInBackend = append(anyInBackend, a)
		}
	}
	return anyInBackend, upstream, false
}

// switchedOffLocked returns an enabled account of backendID that has the
// requested model switched off, so the request fails instead of routing elsewhere.
func (r *Router) switchedOffLocked(backendID, upstream string) *config.AccountConfig {
	for i := range r.cfg.Accounts {
		a := &r.cfg.Accounts[i]
		if !a.Enabled || a.Backend != backendID {
			continue
		}
		if slices.Contains(a.DisabledModels, upstream) || slices.Contains(a.DisabledModels, backendID+"/"+upstream) {
			return a
		}
	}
	return nil
}

func matchProjectPattern(ruleProj, reqProj string) (matched bool, exact bool) {
	rp := strings.TrimSpace(ruleProj)
	if rp == "" {
		return true, false
	}
	qp := strings.TrimSpace(reqProj)
	if qp == "" {
		return false, false
	}
	if strings.EqualFold(rp, qp) {
		return true, true
	}
	if ok, err := path.Match(strings.ToLower(rp), strings.ToLower(qp)); err == nil && ok {
		return true, false
	}
	if before, ok := strings.CutSuffix(rp, "*"); ok {
		prefix := strings.ToLower(before)
		if strings.HasPrefix(strings.ToLower(qp), prefix) {
			return true, false
		}
	}
	return false, false
}

func (r *Router) matchRuleLocked(model, backendID, project string, accounts []*config.AccountConfig) config.RoutingRule {
	// Match against both requested model (e.g. "gemini-4-neon") and qualified "<backend>/<model>" (e.g. "agy/gemini-4-neon").
	targets := []string{model}
	if backendID != "" && !strings.HasPrefix(model, backendID+"/") {
		targets = append(targets, backendID+"/"+model)
	}
	// Routing rules saved under the old doubled ID and under the listed short ID both apply.
	if backendID != "" {
		if rest, ok := strings.CutPrefix(model, backendID+"/"+backendID+"/"); ok {
			targets = append(targets, backendID+"/"+rest)
		} else if strings.HasPrefix(model, backendID+"/") {
			targets = append(targets, backendID+"/"+model)
		}
	}

	var best *config.RoutingRule
	bestScore := -1
	for i := range r.cfg.Routing {
		rule := &r.cfg.Routing[i]
		projMatched, projExact := matchProjectPattern(rule.Project, project)
		if !projMatched {
			continue
		}
		projBonus := 0
		if strings.TrimSpace(rule.Project) != "" {
			projBonus = 10000 + len(strings.TrimSuffix(rule.Project, "*"))
			if projExact {
				projBonus += 1000
			}
		}

		for _, t := range targets {
			if rule.Pattern == t {
				score := projBonus + 500 + len(t)
				if score > bestScore {
					bestScore = score
					best = rule
				}
				continue
			}
			matched, err := path.Match(rule.Pattern, t)
			if !matched || err != nil {
				if before, ok := strings.CutSuffix(rule.Pattern, "*"); ok {
					prefix := before
					matched = strings.HasPrefix(t, prefix)
				}
			}
			if matched {
				score := projBonus + len(strings.TrimSuffix(rule.Pattern, "*"))
				if score > bestScore {
					bestScore = score
					best = rule
				}
			}
		}
	}
	if best != nil {
		return *best
	}
	ids := make([]string, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	return config.RoutingRule{
		Pattern:                     model,
		Project:                     project,
		Accounts:                    ids,
		Strategy:                    config.StrategyFailover,
		AllowCrossAccountRetryOn429: true,
	}
}

func (r *Router) orderCandidatesLocked(rule config.RoutingRule, matched []*config.AccountConfig) []string {
	if len(rule.Accounts) == 0 {
		out := make([]string, 0, len(matched))
		for _, a := range matched {
			out = append(out, a.ID)
		}
		return out
	}
	allowed := make(map[string]bool, len(matched))
	for _, a := range matched {
		allowed[a.ID] = true
	}
	out := make([]string, 0, len(rule.Accounts))
	for _, id := range rule.Accounts {
		if allowed[id] {
			out = append(out, id)
		} else if acct := r.cfg.FindAccount(id); acct != nil && allowed[acct.ID] {
			out = append(out, acct.ID)
		}
	}
	if len(out) == 0 {
		for _, a := range matched {
			out = append(out, a.ID)
		}
	}
	return out
}
