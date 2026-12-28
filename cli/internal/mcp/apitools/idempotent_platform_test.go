// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// idempotentPlatform is a fake API that keeps sandbox creates and forks the
// way the platform does: one operation per idempotency key, bound to the
// request it was first sent with. A repeat of that request under the key
// answers with the same sandbox; another request under it is a conflict.
type idempotentPlatform struct {
	// refuseDefaultLifetime refuses every create that sets
	// lifecycle_policy.timeout_seconds, before anything is created.
	refuseDefaultLifetime bool
	// loseFirstAnswer creates the first sandbox, then answers 503, as when
	// the response is lost after the platform acted.
	loseFirstAnswer bool

	mu         sync.Mutex
	operations map[string]idempotentOperation
}

type idempotentOperation struct {
	request string
	reply   string
}

func (p *idempotentPlatform) reply(r *http.Request, raw []byte) runtimeReply {
	p.mu.Lock()
	defer p.mu.Unlock()
	refuse := func(status int, code, message string) runtimeReply {
		body, _ := json.Marshal(map[string]string{"code": code, "message": message, "source": "DAYTONA_API"})
		return runtimeReply{status: status, body: string(body)}
	}
	body := map[string]any{}
	if len(raw) > 0 && json.Unmarshal(raw, &body) != nil {
		return refuse(400, "BAD_REQUEST", "invalid body")
	}
	header := r.Header.Get("Idempotency-Key")
	bodyKey, _ := body["idempotency_key"].(string)
	if header != "" && bodyKey != "" && header != bodyKey {
		return refuse(400, "BAD_REQUEST", "the Idempotency-Key header and the body's idempotency_key differ")
	}
	key := header + bodyKey
	if header != "" && bodyKey != "" {
		key = header
	}
	if key == "" {
		return refuse(400, "BAD_REQUEST", "creates in this region require an idempotency key")
	}
	if policy, ok := body["lifecycle_policy"].(map[string]any); ok && p.refuseDefaultLifetime {
		if _, set := policy["timeout_seconds"]; set {
			return refuse(400, "BAD_REQUEST", "timeout_seconds exceeds organization maximum")
		}
	}
	// The key and the server-side hold are not part of the request a key
	// binds to.
	delete(body, "idempotency_key")
	delete(body, "wait_seconds")
	canonical, _ := json.Marshal(body)
	request := r.URL.Path + " " + string(canonical)
	if existing, ok := p.operations[key]; ok {
		if existing.request != request {
			return refuse(409, "CONFLICT", "this idempotency key is bound to a different request")
		}
		return runtimeReply{status: 202, body: existing.reply}
	}
	if p.operations == nil {
		p.operations = map[string]idempotentOperation{}
	}
	id := fmt.Sprintf("sbx_created%d", len(p.operations)+1)
	reply := fmt.Sprintf(`{"id":%q,"name":"fixture","status":"pending","toolbox_proxy_url":"https://tools.example.test","region_id":"us","wait_cap_seconds":0}`, id)
	if source, fork := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/fork"); fork {
		reply = fmt.Sprintf(`{"id":%q,"forked_from":%q,"status":"pending","toolbox_proxy_url":"https://tools.example.test"}`, id, source)
	}
	p.operations[key] = idempotentOperation{request: request, reply: reply}
	if p.loseFirstAnswer && len(p.operations) == 1 {
		return refuse(503, "SERVICE_UNAVAILABLE", "unavailable")
	}
	return runtimeReply{status: 202, body: reply}
}

// created lists the IDs of every sandbox the fake created.
func (p *idempotentPlatform) created(t *testing.T) []string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make([]string, 0, len(p.operations))
	for _, operation := range p.operations {
		var reply struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(operation.reply), &reply))
		ids = append(ids, reply.ID)
	}
	return ids
}

var namedKey = regexp.MustCompile(`body idempotency_key "((?:[^"\\]|\\.)*)"`)

// hintedKey is the key a failure tells the caller to repeat the call with.
func hintedKey(t *testing.T, text string) string {
	t.Helper()
	match := namedKey.FindStringSubmatch(text)
	require.NotNil(t, match, "no key named in %q", text)
	key, err := strconv.Unquote(`"` + match[1] + `"`)
	require.NoError(t, err, "key named in %q is not a quoted string", text)
	return key
}
