package codexstatusline

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	serverName          = "statusline"
	protocolVersion     = "2025-06-18"
	statuslineStateMeta = "com.openai/codex-statusline-state"
	maxMCPMessageBytes  = 8 << 20
)

// Serve runs the minimal MCP stdio surface Codex needs for an extension
// statusline: initialize, tool/resource discovery, and resource reads.
func Serve(in io.Reader, out io.Writer, cacheDir, version string) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), maxMCPMessageBytes)
	encoder := json.NewEncoder(out)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var request rpcRequest
		if err := json.Unmarshal(line, &request); err != nil {
			if err := encoder.Encode(errorResponse(nil, -32700, "parse error")); err != nil {
				return err
			}
			continue
		}
		if isNotification(request) {
			// Notifications do not have responses. "notifications/initialized"
			// is the only one needed for the legacy MCP handshake.
			continue
		}
		if strings.TrimSpace(request.Method) == "" {
			if err := encoder.Encode(errorResponse(request.ID, -32600, "invalid request: missing method")); err != nil {
				return err
			}
			continue
		}

		result, rpcErr := handleRequest(request, cacheDir, version)
		response := rpcResponse{
			JSONRPC: "2.0",
			ID:      request.ID,
		}
		if rpcErr != nil {
			response.Error = rpcErr
		} else {
			response.Result = result
		}
		if err := encoder.Encode(response); err != nil {
			return err
		}
	}
	return scanner.Err()
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func handleRequest(request rpcRequest, cacheDir, version string) (any, *rpcError) {
	switch request.Method {
	case "initialize":
		return map[string]any{
			// We implement this compatibility version only. A client offering a
			// newer lifecycle must fall back rather than receive a false claim.
			"protocolVersion": protocolVersion,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    serverName,
				"version": version,
			},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": []any{statuslineTool(version)}}, nil
	case "resources/list":
		return map[string]any{"resources": []any{
			map[string]any{
				"uri":         ResourceURI,
				"name":        "Statusline",
				"description": "Two-line Codex status line",
				"mimeType":    "application/json",
			},
		}}, nil
	case "resources/read":
		return readResource(request.Params, cacheDir)
	case "tools/call":
		var params struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return nil, invalidParams("invalid tools/call params")
		}
		if params.Name != ToolName {
			return nil, invalidParams("unknown tool " + params.Name)
		}
		return map[string]any{
			"content": []any{
				map[string]any{
					"type": "text",
					"text": "This tool provides the Codex statusline resource.",
				},
			},
			"isError": false,
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found: " + request.Method}
	}
}

func statuslineTool(version string) map[string]any {
	return map[string]any{
		"name":        ToolName,
		"title":       "Statusline",
		"description": "Renders the current Codex session as a compact two-line footer.",
		"inputSchema": map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
		"annotations": map[string]any{"readOnlyHint": true},
		"_meta": map[string]any{
			"openai/ui": map[string]any{
				"entrypoints": []any{
					map[string]any{
						"type":        "statusline",
						"resourceUri": ResourceURI,
					},
				},
			},
			// This is a UI-only provider, not a model-facing tool.
			"ui":      map[string]any{"visibility": []any{}},
			"version": version,
		},
	}
}

func readResource(params json.RawMessage, cacheDir string) (any, *rpcError) {
	var p struct {
		URI  string                     `json:"uri"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil, invalidParams("invalid resources/read params")
	}
	if p.URI != ResourceURI {
		return nil, &rpcError{Code: -32002, Message: "resource not found: " + p.URI}
	}
	state, ok := p.Meta[statuslineStateMeta]
	if !ok || len(state) == 0 {
		return nil, invalidParams("missing " + statuslineStateMeta)
	}

	tree, err := BuildTree(state, cacheDir)
	if err != nil {
		if errors.Is(err, errInvalidState) {
			return nil, invalidParams(err.Error())
		}
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}
	return map[string]any{
		"contents": []any{
			map[string]any{
				"uri":      ResourceURI,
				"mimeType": "application/json",
				"text":     string(tree),
			},
		},
	}, nil
}

func isNotification(request rpcRequest) bool {
	id := bytes.TrimSpace(request.ID)
	if len(id) == 0 {
		return true
	}
	return bytes.Equal(id, []byte("null")) && strings.HasPrefix(request.Method, "notifications/")
}

func invalidParams(message string) *rpcError {
	return &rpcError{Code: -32602, Message: message}
}

func errorResponse(id json.RawMessage, code int, message string) rpcResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	}
}
