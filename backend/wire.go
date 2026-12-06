package backend

// The agent protocol frames (PRD §10 "Agent protocol"): small JSON frames
// on one WebSocket. Shared by the control plane's hub (srv/agent_hub.go)
// and the agent (agent/), so both sides speak exactly the same struct.

import "encoding/json"

// Frame is one message in either direction. Unknown types are ignored so
// the protocol can grow.
type Frame struct {
	Type  string `json:"type"`
	ID    string `json:"id,omitempty"`   // instance external id
	Spec  *Spec  `json:"spec,omitempty"` // create only
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
	Code  int    `json:"code,omitempty"` // exit code (exited)
	// hello / pong (agent → control plane)
	AgentID int64  `json:"agentId,omitempty"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Slots   int    `json:"slots,omitempty"`
	VMTool  string `json:"vmTool,omitempty"`
	VMs     int    `json:"vms,omitempty"`
	// list response
	IDs []string `json:"ids,omitempty"`
}

// Encode serialises a frame for the wire.
func (f Frame) Encode() ([]byte, error) { return json.Marshal(f) }

// DecodeFrame parses one frame; ok is false for malformed JSON.
func DecodeFrame(raw []byte) (Frame, bool) {
	var f Frame
	if err := json.Unmarshal(raw, &f); err != nil || f.Type == "" {
		return Frame{}, false
	}
	return f, true
}
