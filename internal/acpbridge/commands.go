package acpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/skills"
)

// syntheticCompactCommand is advertised when the active model's upstream does
// not offer its own /compact command, so hosts such as T3 Code can still run
// /compact through apx's summarize-and-reset path.
func syntheticCompactCommand() map[string]any {
	return map[string]any{
		"name":        "compact",
		"description": "Compact conversation context",
		"input":       map[string]any{"hint": "optional focus"},
	}
}

func hasCommandInList(list []map[string]any, name string) bool {
	for _, c := range list {
		raw, _ := c["name"].(string)
		if strings.TrimPrefix(strings.TrimSpace(raw), "/") == name {
			return true
		}
	}
	return false
}

// hasNativeCommand reports whether the current model's upstream ACP agent
// advertised the given slash command natively.
func (s *Server) hasNativeCommand(bs *bridgeSession, name string) bool {
	bs.cmdMu.Lock()
	defer bs.cmdMu.Unlock()
	return hasCommandInList(bs.commands, name)
}

// sendCommands lists to the host the agent's own slash commands as the agent
// sent them, followed by a synthetic /compact when includeSyntheticCompact is
// true and the agent did not list one, followed by the user's and project's
// skills. Hosts such as T3 Code read a command whose name starts with "$" as a
// skill.
func sendCommands(notify func(string, any), sessionID string, native []map[string]any, found []skills.Skill, includeSyntheticCompact bool) {
	commands := make([]map[string]any, 0, len(native)+len(found)+1)
	taken := make(map[any]bool, len(native)+1)
	for _, c := range native {
		commands = append(commands, c)
		taken[c["name"]] = true
	}
	if includeSyntheticCompact && !hasCommandInList(native, "compact") {
		c := syntheticCompactCommand()
		commands = append(commands, c)
		taken[c["name"]] = true
	}
	for _, s := range found {
		if name := "$" + s.Name; !taken[name] {
			commands = append(commands, map[string]any{"name": name, "description": s.Description})
		}
	}
	notify("session/update", map[string]any{
		"sessionId": sessionID,
		"update": map[string]any{
			"sessionUpdate":     "available_commands_update",
			"availableCommands": commands,
		},
	})
}

// commandReceiver passes the agent's command lists for bs to the host until the
// session switches model.
func (s *Server) commandReceiver(bs *bridgeSession, notify func(string, any)) func(json.RawMessage) {
	bs.cmdMu.Lock()
	defer bs.cmdMu.Unlock()
	model := bs.cmdModel
	return func(raw json.RawMessage) {
		var list []map[string]any
		if json.Unmarshal(raw, &list) != nil {
			return
		}
		s.sessMu.Lock()
		cwd := bs.cwd
		hasModel := bs.model != ""
		s.sessMu.Unlock()
		bs.cmdMu.Lock()
		if model != bs.cmdModel {
			bs.cmdMu.Unlock()
			return
		}
		bs.commands = list
		bs.cmdMu.Unlock()
		sendCommands(notify, bs.id, list, s.gw.UserSkills(cwd), hasModel)
	}
}

// prepareSession opens the upstream session for the current model in the
// background, so the host can offer the agent's commands before the first
// prompt. A prompt waits for it.
func (s *Server) prepareSession(ctx context.Context, wg *sync.WaitGroup, bs *bridgeSession, notify func(string, any)) {
	done := make(chan struct{})
	s.sessMu.Lock()
	previous := bs.prepared
	bs.prepared = done
	permMode, upstreamACPMode := s.resolvePromptPermissions(bs.mode, bs.hostMode)
	req := backend.ChatRequest{
		Model:                  bs.model,
		ReasoningEffort:        bs.effort,
		PermissionMode:         permMode,
		HostDecidesPermissions: permMode == "",
		ACPMode:                upstreamACPMode,
		MCPServers:             bs.mcpServers,
		HostTools:              s.hostTools(),
		Messages:               append([]backend.Message(nil), bs.history...),
		ResumeSession:          bs.agentSession,
		Stream:                 true,
		SessionKey:             bs.id,
		Cwd:                    bs.cwd,
	}
	s.sessMu.Unlock()

	// Take the left model's commands off the host's list.
	bs.cmdMu.Lock()
	bs.cmdModel++
	// The left model's list stays on the host until the new one replaces it:
	// a list without the agent's own commands would read as "no /compact".
	bs.commands = nil
	gen := bs.cmdModel
	bs.cmdMu.Unlock()
	req.OnCommands = s.commandReceiver(bs, notify)

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		if previous != nil {
			<-previous
		}
		// Skills go out with the agent's commands. If the agent never lists
		// any, send them alone once its session is open or has failed to open.
		defer s.sendSkillsIfNoCommands(bs, gen, notify, req.Cwd)
		if req.Model == "" || ctx.Err() != nil {
			return
		}
		prepareCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := s.gw.PrepareAgentSession(prepareCtx, req); err != nil && ctx.Err() == nil {
			if logs := s.gw.Logs(); logs != nil {
				logs.Warn("acp", fmt.Sprintf("open session for %s ahead of the first prompt: %v", req.Model, err))
			}
		}
	}()
}

// sendSkillsIfNoCommands lists synthetic /compact (when a model is selected)
// and skills when the model of generation gen gave the host no command list.
// Hosts that look for /compact in the first list they get would otherwise stop
// at a list of skills.
func (s *Server) sendSkillsIfNoCommands(bs *bridgeSession, gen int, notify func(string, any), cwd string) {
	s.sessMu.Lock()
	hasModel := bs.model != ""
	s.sessMu.Unlock()
	bs.cmdMu.Lock()
	skip := gen != bs.cmdModel || len(bs.commands) > 0
	bs.cmdMu.Unlock()
	if skip {
		return
	}
	found := s.gw.UserSkills(cwd)
	if len(found) > 0 || hasModel {
		sendCommands(notify, bs.id, nil, found, hasModel)
	}
}
