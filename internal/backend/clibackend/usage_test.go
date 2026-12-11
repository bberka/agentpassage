package clibackend

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

func TestParseUsageLine(t *testing.T) {
	for name, tc := range map[string]struct {
		line string
		want *backend.Usage
	}{
		"claude assistant": {
			line: `{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":80}}}`,
			want: &backend.Usage{PromptTokens: 95, CompletionTokens: 20, TotalTokens: 115, CacheReadTokens: 80, CacheWriteTokens: 5},
		},
		"claude result": {
			line: `{"type":"result","session_id":"s","result":"hi","usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":80}}`,
			want: &backend.Usage{PromptTokens: 95, CompletionTokens: 20, TotalTokens: 115, CacheReadTokens: 80, CacheWriteTokens: 5},
		},
		"codex turn completed": {
			line: `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":80,"output_tokens":20}}`,
			want: &backend.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CacheReadTokens: 80},
		},
		"codex openai style": {
			line: `{"type":"turn.completed","usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":80}}}`,
			want: &backend.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CacheReadTokens: 80},
		},
		"sub-agent call is not the turn": {
			line: `{"type":"assistant","parent_tool_use_id":"t","message":{"usage":{"input_tokens":500,"output_tokens":5}}}`,
			want: nil,
		},
		"no usage": {
			line: `{"type":"system","session_id":"s"}`,
			want: nil,
		},
		"zero usage": {
			line: `{"type":"turn.completed","usage":{"input_tokens":0,"output_tokens":0}}`,
			want: nil,
		},
		"plain text": {
			line: `not json`,
			want: nil,
		},
	} {
		got := parseUsageLine(tc.line)
		if (got == nil) != (tc.want == nil) {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
			continue
		}
		if got != nil && *got != *tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}

// TestHelperUsageCLIProcess reports usage the way Claude stream-json and Codex
// turn.completed do, after its text.
func TestHelperUsageCLIProcess(t *testing.T) {
	mode := os.Getenv("APX_TEST_CLI_USAGE_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "claude":
		fmt.Println(`{"type":"system","session_id":"u-sess"}`)
		fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`)
		fmt.Println(`{"type":"assistant","session_id":"u-sess","message":{"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":80}}}`)
		fmt.Println(`{"type":"result","session_id":"u-sess","result":"hi","usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":80}}`)
	case "codex":
		fmt.Println(`{"type":"thread.started","thread_id":"u-thread"}`)
		fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","text":"hi"}}`)
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":80,"output_tokens":20}}`)
	}
	os.Exit(0)
}

func TestCLIStreamAndCompleteReportUsage(t *testing.T) {
	for _, tc := range []struct {
		backendID string
		want      backend.Usage
	}{
		{"claude", backend.Usage{PromptTokens: 95, CompletionTokens: 20, TotalTokens: 115, CacheReadTokens: 80, CacheWriteTokens: 5}},
		{"codex", backend.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CacheReadTokens: 80}},
	} {
		t.Run(tc.backendID, func(t *testing.T) {
			dir := t.TempDir()
			reg, _ := descriptors.LoadRegistry(dir)
			mgr := NewManager(dir, reg, nil)
			acct := config.AccountConfig{
				ID: tc.backendID + "-usage", Name: "usage", Kind: config.KindCLI, Backend: tc.backendID,
				Enabled: true, UseHostProfile: true,
				CustomCommand: []string{os.Args[0], "-test.run=TestHelperUsageCLIProcess", "--", "{prompt}"},
				CustomEnv:     map[string]string{"APX_TEST_CLI_USAGE_MODE": tc.backendID},
			}
			req := backend.ChatRequest{
				Model: tc.backendID + "/default", UpstreamModel: "default",
				Messages: []backend.Message{{Role: "user", Content: "ping"}}, SessionKey: "conv-usage",
			}
			var streamed *backend.Usage
			var text strings.Builder
			err := mgr.Stream(context.Background(), acct, req, func(ch backend.StreamChunk) error {
				text.WriteString(ch.Delta)
				if ch.Usage != nil {
					streamed = ch.Usage
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if text.String() != "hi" {
				t.Fatalf("text = %q, want hi", text.String())
			}
			if streamed == nil || *streamed != tc.want {
				t.Fatalf("Stream usage = %+v, want %+v", streamed, tc.want)
			}
			resp, err := mgr.Complete(context.Background(), acct, req)
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if resp.Content != "hi" {
				t.Fatalf("Complete content = %q, want hi", resp.Content)
			}
			if resp.Usage != tc.want {
				t.Fatalf("Complete usage = %+v, want %+v", resp.Usage, tc.want)
			}
		})
	}
}
