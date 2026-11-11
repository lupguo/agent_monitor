// Package langfuse encodes observations as OTLP spans and exports them to Langfuse.
package langfuse

import "crypto/sha256"

// TraceID derives the deterministic 16-byte trace ID of a turn.
func TraceID(agent, sessionID, traceKey string) []byte {
	h := sha256.Sum256([]byte("trace|" + agent + "|" + sessionID + "|" + traceKey))
	return h[:16]
}

// SpanID derives the deterministic 8-byte span ID of an observation key.
func SpanID(agent, sessionID, key string) []byte {
	h := sha256.Sum256([]byte("span|" + agent + "|" + sessionID + "|" + key))
	return h[:8]
}
