package walletconnect

import (
	"encoding/json"
)

// jsonrpcError is the wire form of JSON-RPC 2.0 errors (session + pairing).
type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

// wireRPC is a decoded JSON-RPC frame from a peer (dApp) after WC decrypt.
// ID is always json.RawMessage so we never depend on uint64 struct tags
// (which break on string "id" values).
type wireRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *jsonrpcError   `json:"error"`
}

func decodeWireRPC(plaintext []byte) (*wireRPC, error) {
	var w wireRPC
	if err := json.Unmarshal(plaintext, &w); err != nil {
		return nil, err
	}
	return &w, nil
}
