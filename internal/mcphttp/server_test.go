package mcphttp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func postRPC(t *testing.T, url string, payload map[string]any) *http.Response {
	t.Helper()
	body, _ := json.Marshal(payload)
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestInitializeHandshakeAndToolCall(t *testing.T) {
	srv, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	url := srv.URL("tok1")
	srv.Register("tok1", func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		if name != "ask_user" {
			t.Fatalf("tool name = %q", name)
		}
		var in struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			t.Fatal(err)
		}
		return "answered:" + in.Questions[0].Question, nil
	})

	// fx probes server/discover first and uses initialize when it returns 404.
	disc := postRPC(t, url, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "server/discover", "params": map[string]any{}})
	if disc.StatusCode != http.StatusNotFound {
		t.Fatalf("discover status = %d", disc.StatusCode)
	}
	disc.Body.Close()

	initResp := postRPC(t, url, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-11-25"},
	})
	defer initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d", initResp.StatusCode)
	}
	if initResp.Header.Get("MCP-Session-Id") == "" {
		t.Fatal("missing MCP-Session-Id header")
	}
	var initOut struct {
		Result struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.NewDecoder(initResp.Body).Decode(&initOut); err != nil {
		t.Fatal(err)
	}
	if initOut.Result.ProtocolVersion != "2025-11-25" {
		t.Fatalf("protocolVersion = %q", initOut.Result.ProtocolVersion)
	}
	if _, ok := initOut.Result.Capabilities["tools"]; !ok {
		t.Fatalf("tools capability missing: %+v", initOut.Result.Capabilities)
	}

	notif := postRPC(t, url, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if notif.StatusCode != http.StatusAccepted {
		t.Fatalf("initialized notification status = %d", notif.StatusCode)
	}
	notif.Body.Close()

	listResp := postRPC(t, url, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	defer listResp.Body.Close()
	var listOut struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listOut); err != nil {
		t.Fatal(err)
	}
	if len(listOut.Result.Tools) != 3 || listOut.Result.Tools[0].Name != "ask_user" || listOut.Result.Tools[1].Name != "request_bypass" || listOut.Result.Tools[2].Name != "set_reply_mode" {
		t.Fatalf("tools = %+v", listOut.Result.Tools)
	}

	callResp := postRPC(t, url, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name": "ask_user",
			"arguments": map[string]any{
				"questions": []any{map[string]any{"question": "继续吗？"}},
			},
		},
	})
	defer callResp.Body.Close()
	raw := new(bytes.Buffer)
	_, _ = raw.ReadFrom(callResp.Body)
	if !strings.Contains(raw.String(), "answered:继续吗？") {
		t.Fatalf("tools/call response = %s", raw.String())
	}
}

func TestUnknownTokenAndMethod(t *testing.T) {
	srv, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if resp, err := http.Post(srv.URL("missing"), "application/json", strings.NewReader(`{}`)); err != nil {
		t.Fatal(err)
	} else {
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("missing token status = %d", resp.StatusCode)
		}
		resp.Body.Close()
	}
	srv.Register("t", func(context.Context, string, json.RawMessage) (string, error) { return "", nil })
	resp := postRPC(t, srv.URL("t"), map[string]any{"jsonrpc": "2.0", "id": 1, "method": "nope"})
	defer resp.Body.Close()
	var out struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if out.Error.Code != -32601 {
		t.Fatalf("error code = %d", out.Error.Code)
	}
}
