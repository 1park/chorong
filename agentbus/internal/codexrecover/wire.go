package codexrecover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/gorilla/websocket"
)

type rpc struct {
	conn *websocket.Conn
	next int
}

type response struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
}

func openRPC(ctx context.Context, path string) (*rpc, error) {
	if err := privateSocket(path); err != nil {
		return nil, err
	}
	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
			if err != nil {
				return nil, fmt.Errorf("dial managed socket: %w", err)
			}
			if err := checkPeer(conn); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return conn, nil
		},
	}
	// The HTTP upgrade and all subsequent frames travel over the private
	// Unix socket selected above. There is no TCP or proxy fallback.
	conn, _, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if err != nil {
		return nil, fmt.Errorf("connect managed App Server: %w", err)
	}
	conn.SetReadLimit(4 << 20)
	client := &rpc{conn: conn}
	err = client.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "agentbus-quota-recovery", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, nil)
	if err == nil {
		err = conn.WriteJSON(map[string]string{"method": "initialized"})
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("initialize managed App Server: %w", err)
	}
	return client, nil
}

func privateSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("socket must be an absolute, clean path")
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || !ownedSocketFile(fi) {
		return errors.New("managed endpoint must be a socket owned by the current user")
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 || !ownedSocketFile(dir) {
		return errors.New("managed socket requires a private parent directory owned by the current user")
	}
	return nil
}

func (c *rpc) call(ctx context.Context, method string, params any, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if err := c.conn.SetReadDeadline(deadline); err != nil {
		return fmt.Errorf("set read deadline: %w", err)
	}
	if err := c.conn.SetWriteDeadline(deadline); err != nil {
		return fmt.Errorf("set write deadline: %w", err)
	}
	c.next++
	if err := c.conn.WriteJSON(map[string]any{"id": c.next, "method": method, "params": params}); err != nil {
		return fmt.Errorf("send %s: %w", method, err)
	}
	for {
		var msg response
		if err := c.conn.ReadJSON(&msg); err != nil {
			return fmt.Errorf("read %s: %w", method, err)
		}
		// In particular, account/rateLimits/updated is not a fresh
		// account-scoped authorization and cannot satisfy this request.
		if msg.ID != c.next || (msg.Error == nil && len(msg.Result) == 0) {
			continue
		}
		if msg.Error != nil {
			// Avoid printing server-provided text or data that can carry
			// account information or original input.
			return fmt.Errorf("%s rejected (RPC %d)", method, msg.Error.Code)
		}
		if value != nil {
			if err := json.Unmarshal(msg.Result, value); err != nil {
				return fmt.Errorf("decode %s: %w", method, err)
			}
		}
		return nil
	}
}

type thread struct {
	ID     string `json:"id"`
	Status struct {
		Type  string   `json:"type"`
		Flags []string `json:"activeFlags"`
	} `json:"status"`
	Turns []turn `json:"turns"`
}

type turn struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	CompletedAt int64  `json:"completedAt"`
	Error       *struct {
		Code json.RawMessage `json:"codexErrorInfo"`
	} `json:"error"`
	Items []item `json:"items"`
}

type item struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

type input struct {
	Type     string            `json:"type"`
	Text     string            `json:"text"`
	Elements []json.RawMessage `json:"text_elements,omitempty"`
}

func (c *rpc) readThread(ctx context.Context, id string) (thread, error) {
	var result struct {
		Thread thread `json:"thread"`
	}
	err := c.call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": false}, &result)
	if err != nil {
		return thread{}, err
	}
	if result.Thread.ID != id {
		return thread{}, fmt.Errorf("%w: server returned a different thread", ErrBindingChanged)
	}
	var recent struct {
		Data []turn `json:"data"`
	}
	err = c.call(ctx, "thread/turns/list", map[string]any{
		"threadId": id, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
	}, &recent)
	if err != nil {
		return thread{}, err
	}
	if recent.Data == nil || len(recent.Data) > 1 {
		return thread{}, errors.New("server did not return a bounded latest-turn page")
	}
	result.Thread.Turns = recent.Data
	return result.Thread, nil
}

func (c *rpc) checkFailure(ctx context.Context, t thread, id string) error {
	if err := t.matchTerminalFailure(id); err != nil {
		return err
	}
	var page struct {
		Data []struct {
			TurnID string `json:"turnId"`
			Item   item   `json:"item"`
		} `json:"data"`
		NextCursor string `json:"nextCursor"`
	}
	if err := c.call(ctx, "thread/items/list", map[string]any{
		"threadId": t.ID, "turnId": id, "limit": 2, "sortDirection": "asc",
	}, &page); err != nil {
		return err
	}
	if page.NextCursor != "" || len(page.Data) != 1 || page.Data[0].TurnID != id {
		return errors.New("failed turn does not contain exactly one known item")
	}
	return checkUserInput(page.Data[0].Item)
}

func (c *rpc) quota(ctx context.Context) (limits, error) {
	var l limits
	err := c.call(ctx, "account/rateLimits/read", nil, &l)
	return l, err
}

func (c *rpc) emptyQueue(ctx context.Context, threadID string) error {
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	err := c.call(ctx, "thread/queue/list", map[string]any{"threadId": threadID, "limit": 1}, &list)
	if err == nil && (list.Data == nil || len(list.Data) != 0) {
		err = errors.New("managed Codex queue is not confirmed empty")
	}
	return err
}

func (c *rpc) chatGPTAccount(ctx context.Context) error {
	var info struct {
		Account *struct {
			Kind string `json:"type"`
		} `json:"account"`
	}
	if err := c.call(ctx, "account/read", map[string]bool{"refreshToken": false}, &info); err != nil {
		return err
	}
	if info.Account == nil || info.Account.Kind != "chatgpt" {
		return errors.New("active ChatGPT authentication is unavailable or changed")
	}
	return nil
}
