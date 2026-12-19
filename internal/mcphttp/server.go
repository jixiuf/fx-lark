// Package mcphttp serves a minimal MCP Streamable HTTP endpoint on loopback for
// fx acp sessions. Each Feishu conversation gets its own token path so a tool
// call maps back to the right conversation.
package mcphttp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

type Handler func(ctx context.Context, toolName string, args json.RawMessage) (string, error)

type Server struct {
	ln       net.Listener
	httpSrv  *http.Server
	baseURL  string
	mu       sync.Mutex
	handlers map[string]Handler
}

func New() (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{
		ln:       ln,
		baseURL:  "http://" + ln.Addr().String() + "/mcp/",
		handlers: make(map[string]Handler),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp/", s.handleMCP)
	s.httpSrv = &http.Server{Handler: mux}
	go func() { _ = s.httpSrv.Serve(ln) }()
	return s, nil
}

func (s *Server) URL(token string) string {
	return s.baseURL + token
}

func (s *Server) Register(token string, handler Handler) {
	s.mu.Lock()
	s.handlers[token] = handler
	s.mu.Unlock()
}

func (s *Server) Unregister(token string) {
	s.mu.Lock()
	delete(s.handlers, token)
	s.mu.Unlock()
}

func (s *Server) Close() error {
	return s.httpSrv.Close()
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/mcp/")
	if token == "" || strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	handler := s.handlers[token]
	s.mu.Unlock()
	if handler == nil {
		http.NotFound(w, r)
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		s.handlePost(w, r, token, handler)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handlePost(w http.ResponseWriter, r *http.Request, token string, handler Handler) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 128*1024))
	if err != nil {
		writeRPCError(w, nil, -32700, "parse error")
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, nil, -32700, "parse error")
		return
	}
	hasID := len(req.ID) > 0 && string(req.ID) != "null"

	switch req.Method {
	case "server/discover":
		// fx probes server/discover first and uses the initialize handshake
		// when the endpoint returns 404.
		w.WriteHeader(http.StatusNotFound)
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
	default:
		if !hasID {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("MCP-Session-Id", "fx-lark-"+token)
			writeRPCResult(w, req.ID, map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fx-lark", "version": "0.1.0"},
				"instructions":    "Use the ask_user tool to ask the user questions in Feishu with clickable options.",
			})
		case "ping":
			writeRPCResult(w, req.ID, map[string]any{})
		case "tools/list":
			writeRPCResult(w, req.ID, map[string]any{"tools": []any{ToolDefinition(), BypassToolDefinition(), ReplyModeToolDefinition()}})
		case "tools/call":
			s.handleToolCall(w, r, req, handler)
		default:
			writeRPCError(w, req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

func (s *Server) handleToolCall(w http.ResponseWriter, r *http.Request, req rpcRequest, handler Handler) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeRPCError(w, req.ID, -32602, "invalid params")
		return
	}
	if params.Name != "ask_user" && params.Name != "request_bypass" {
		writeRPCError(w, req.ID, -32602, "unknown tool: "+params.Name)
		return
	}
	text, err := handler(r.Context(), params.Name, params.Arguments)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeRPCResult(w, req.ID, map[string]any{
			"content": []any{map[string]any{"type": "text", "text": params.Name + " failed: " + err.Error()}},
			"isError": true,
		})
		return
	}
	writeRPCResult(w, req.ID, map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
	})
}

// ToolDefinition is the MCP tool exposed to fx.
func ToolDefinition() map[string]any {
	return map[string]any{
		"name": "ask_user",
		"description": "Ask the user a question in Feishu and wait for the answer. " +
			"Single-select options are shown as one-click buttons; multiSelect questions show toggle buttons with a submit button. " +
			"The user can also answer by replying with text. Prefer this tool whenever you need the user to choose, confirm, or clarify before continuing. " +
			"Returns a JSON array of {question, answer} objects, or \"(user cancelled the question)\" if the user cancelled.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"questions": map[string]any{
					"type":     "array",
					"minItems": 1,
					"maxItems": 20,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"question": map[string]any{"type": "string", "description": "The complete question to ask the user."},
							"header":   map[string]any{"type": "string", "description": "Optional short title for the question card."},
							"options": map[string]any{
								"type":        "array",
								"description": "Clickable choices. Omit or leave empty for a free-text question the user answers by replying.",
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"label":       map[string]any{"type": "string", "description": "Short option label (1-5 words or a short phrase)."},
										"description": map[string]any{"type": "string", "description": "Optional explanation of the option."},
									},
									"required": []any{"label"},
								},
							},
							"multiSelect": map[string]any{"type": "boolean", "description": "Allow selecting multiple options."},
						},
						"required": []any{"question"},
					},
				},
			},
			"required": []any{"questions"},
		},
	}
}

// ReplyModeToolDefinition is the agent-controlled reply-policy tool exposed
// to fx: it toggles how a conversation answers. Topic scope is in-memory for
// this conversation; group scope is persisted, adjusts the chat's effective
// groupPolicy, and topics inherit it. Group scope is admin-only.
func ReplyModeToolDefinition() map[string]any {
	return map[string]any{
		"name": "set_reply_mode",
		"description": "Switch how this conversation or the whole group answers messages. " +
			"mode=mention makes the bot answer only messages that @-mention it (stop jumping into " +
			"other people's exchanges); mode=always restores answering every message; mode=default " +
			"clears the override so the topic inherits the group mode and the group follows its " +
			"configured groupPolicy. Call it when the user asks the bot to stay quiet unless mentioned, " +
			"or to restore normal replies. scope=topic (default) applies to the current topic in memory; " +
			"scope=group applies to the whole group, persists across restarts, adjusts that chat's " +
			"effective groupPolicy, and requires a configured admin.",
		"inputSchema": map[string]any{
			"type":     "object",
			"required": []any{"mode"},
			"properties": map[string]any{
				"mode": map[string]any{
					"type":        "string",
					"enum":        []any{"always", "mention", "default"},
					"description": "always: reply to every message. mention: reply only when the message @-mentions the bot. default: clear the override (topic inherits the group mode; the group follows its configured groupPolicy).",
				},
				"scope": map[string]any{
					"type":        "string",
					"enum":        []any{"topic", "group"},
					"description": "topic (default): the current topic, in memory. group: the whole group, persisted and admin-only.",
				},
			},
		},
	}
}

// BypassToolDefinition is the admin-approval tool exposed to fx: it renders a
// confirmation card in the chat, and only an admin's approval records the
// bypass grant.
func BypassToolDefinition() map[string]any {
	return map[string]any{
		"name": "request_bypass",
		"description": "Ask an admin to approve bypassing one chat capability restriction " +
			"(skills / tools / paths / domains / commands / all) via a Feishu confirmation card. " +
			"Use it when a tool call was denied by the chat policy and the work is clearly legitimate, " +
			"or when the user asks whether a restriction can be lifted. Only a configured admin's " +
			"approval takes effect; topic scope lasts for the current topic session, group scope is " +
			"persisted and survives restarts. After approval, tell the user to resend the request so " +
			"the new capability applies.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"restriction": map[string]any{
					"type":        "string",
					"enum":        []any{"all", "skills", "tools", "paths", "domains", "commands"},
					"description": "Which restriction to bypass. Use the type the denied tool call ran into, or \"all\" for every restriction.",
				},
				"scope": map[string]any{
					"type":        "string",
					"enum":        []any{"topic", "group"},
					"description": "How long the bypass lasts: \"topic\" covers the current topic session (in memory), \"group\" covers the whole chat (persisted).",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "Short reason shown on the approval card.",
				},
			},
			"required": []any{"restriction", "scope"},
		},
	}
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": rawID(id), "result": result})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeJSON(w, map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID(id),
		"error":   map[string]any{"code": code, "message": message},
	})
}

func rawID(id json.RawMessage) any {
	if len(id) == 0 || string(id) == "null" {
		return nil
	}
	return id
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func RandomToken() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "token"
	}
	return hex.EncodeToString(buf[:])
}
