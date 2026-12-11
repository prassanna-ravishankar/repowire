package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// mcpToolsKey in daemon_meta records the tool set /mcp lists: a hash of the
// listed names, and since when this machine's daemon has listed it.
const mcpToolsKey = "mcp_tools"

// MCPToolSet is the tool set /mcp lists and the unix second it was first
// listed here. A session whose MCP client listed its tools before Since
// holds an older list.
type MCPToolSet struct {
	Hash  string `json:"hash"`
	Since int64  `json:"since"`
}

// RecordMCPToolSet notes the tool set this daemon lists. Since moves only
// when the hash changes, so a restart on the same tool set keeps it.
func (s *Store) RecordMCPToolSet(ctx context.Context, hash string, now time.Time) (MCPToolSet, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM daemon_meta WHERE key = ?`, mcpToolsKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return MCPToolSet{}, err
	}
	var held MCPToolSet
	if err == nil && json.Unmarshal([]byte(raw), &held) == nil && held.Hash == hash {
		return held, nil
	}
	set := MCPToolSet{Hash: hash, Since: now.Unix()}
	encoded, _ := json.Marshal(set)
	if _, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO daemon_meta(key, value) VALUES (?, ?)`, mcpToolsKey, string(encoded)); err != nil {
		return MCPToolSet{}, err
	}
	return set, nil
}
