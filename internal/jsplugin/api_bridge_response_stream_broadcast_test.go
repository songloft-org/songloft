package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// openRespondedStream 建一条已 open + respond 的流，返回 id 与 recorder。
func openRespondedStream(t *testing.T, h *BridgeHandler) (string, *httptest.ResponseRecorder) {
	t.Helper()
	id := h.nextResponseStreamID()
	recorder := httptest.NewRecorder()
	if stream := h.registerPendingResponseStream(id, recorder); stream == nil {
		t.Fatal("register returned nil")
	}
	openResponseStreamForTest(t, h, id)
	if _, err := h.handleResponseStream("response.streamRespond",
		fmt.Sprintf(`{"requestId":%q,"status":200}`, id)); err != nil {
		t.Fatalf("respond %s: %v", id, err)
	}
	return id, recorder
}

// openUnrespondedStream 建一条已 open 但没有 respond 的流（写它属于协议错误）。
func openUnrespondedStream(t *testing.T, h *BridgeHandler) string {
	t.Helper()
	id := h.nextResponseStreamID()
	if stream := h.registerPendingResponseStream(id, httptest.NewRecorder()); stream == nil {
		t.Fatal("register returned nil")
	}
	openResponseStreamForTest(t, h, id)
	return id
}

type broadcastOutcome struct {
	Written   int      `json:"written"`
	Failed    int      `json:"failed"`
	FailedIDs []string `json:"failedIds"`
}

func decodeBroadcast(t *testing.T, raw string) broadcastOutcome {
	t.Helper()
	var out broadcastOutcome
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode broadcast result %q: %v", raw, err)
	}
	return out
}

func TestResponseStreamBroadcastWritesAllTargets(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	idA, recA := openRespondedStream(t, h)
	idB, recB := openRespondedStream(t, h)
	idC, recC := openRespondedStream(t, h)

	result, err := h.handleResponseStream("response.streamBroadcast",
		fmt.Sprintf(`{"requestIds":[%q,%q,%q],"data":"AQID"}`, idA, idB, idC))
	if err != nil {
		t.Fatalf("broadcast: %v", err)
	}
	out := decodeBroadcast(t, result)
	if out.Written != 3 || out.Failed != 0 || len(out.FailedIDs) != 0 {
		t.Fatalf("outcome = %+v, want written=3 failed=0", out)
	}
	for name, recorder := range map[string]*httptest.ResponseRecorder{"A": recA, "B": recB, "C": recC} {
		got := recorder.Body.Bytes()
		if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
			t.Fatalf("stream %s body = %v, want [1 2 3]", name, got)
		}
	}
}

// 同一份 payload 只解码一次：重复 id 必须去重，否则同一路会被并发写两次。
func TestResponseStreamBroadcastDeduplicatesTargets(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	idA, recA := openRespondedStream(t, h)
	idB, recB := openRespondedStream(t, h)

	result, err := h.handleResponseStream("response.streamBroadcast",
		fmt.Sprintf(`{"requestIds":[%q,%q,%q],"data":"AQID"}`, idA, idA, idB))
	if err != nil {
		t.Fatalf("broadcast: %v", err)
	}
	out := decodeBroadcast(t, result)
	if out.Written != 2 || out.Failed != 0 {
		t.Fatalf("outcome = %+v, want written=2 failed=0", out)
	}
	if got := recA.Body.Len(); got != 3 {
		t.Fatalf("stream A body = %d bytes, want 3（重复目标不能写两次）", got)
	}
	if got := recB.Body.Len(); got != 3 {
		t.Fatalf("stream B body = %d bytes, want 3", got)
	}
}

// 一台音箱离线（流已结束 / id 未知）不能拖垮整次广播：其余目标照常写。
func TestResponseStreamBroadcastSkipsUnavailableTargets(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	idLive, recLive := openRespondedStream(t, h)
	idEnded, _ := openRespondedStream(t, h)
	if _, err := h.handleResponseStream("response.streamEnd", fmt.Sprintf(`{"requestId":%q}`, idEnded)); err != nil {
		t.Fatalf("end: %v", err)
	}

	result, err := h.handleResponseStream("response.streamBroadcast",
		fmt.Sprintf(`{"requestIds":[%q,%q,%q],"data":"AQID"}`, idLive, idEnded, "no-such-id"))
	if err != nil {
		t.Fatalf("broadcast: %v", err)
	}
	out := decodeBroadcast(t, result)
	if out.Written != 1 || out.Failed != 2 {
		t.Fatalf("outcome = %+v, want written=1 failed=2", out)
	}
	if len(out.FailedIDs) != 2 || out.FailedIDs[0] != idEnded || out.FailedIDs[1] != "no-such-id" {
		t.Fatalf("failedIds = %v, want [%s no-such-id]", out.FailedIDs, idEnded)
	}
	if got := recLive.Body.Len(); got != 3 {
		t.Fatalf("live stream body = %d bytes, want 3", got)
	}
}

// 未 respond 的目标属于插件自己的协议错误：计入 failed，但不能当成客户端断开
// 结束流并推 close 事件（那会把插件的订阅者集合误删）。
func TestResponseStreamBroadcastKeepsProtocolErrorTarget(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)
	reasons := closeReasonRecorder(h)

	idLive, recLive := openRespondedStream(t, h)
	idUnresponded := openUnrespondedStream(t, h)

	result, err := h.handleResponseStream("response.streamBroadcast",
		fmt.Sprintf(`{"requestIds":[%q,%q],"data":"AQID"}`, idLive, idUnresponded))
	if err != nil {
		t.Fatalf("broadcast: %v", err)
	}
	out := decodeBroadcast(t, result)
	if out.Written != 1 || out.Failed != 1 || out.FailedIDs[0] != idUnresponded {
		t.Fatalf("outcome = %+v, want written=1 failed=1 (%s)", out, idUnresponded)
	}
	if got := recLive.Body.Len(); got != 3 {
		t.Fatalf("live stream body = %d bytes, want 3", got)
	}
	if got := reasons(); len(got) != 0 {
		t.Fatalf("close events = %v, want none（协议错误不算客户端断开）", got)
	}
	// 目标流仍占配额：协议错误不该被宿主单方面结束。
	if got := h.activeResponseStreams.Load(); got != 2 {
		t.Fatalf("active streams = %d, want 2", got)
	}
}

func TestResponseStreamBroadcastRejectsBadInput(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)
	id, _ := openRespondedStream(t, h)

	oversized := base64.StdEncoding.EncodeToString(make([]byte, maxResponseStreamWriteBytes+1))
	manyIDs := make([]string, maxResponseStreamsPerPlugin+1)
	for i := range manyIDs {
		manyIDs[i] = fmt.Sprintf(`"id-%d"`, i)
	}

	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"empty targets", `{"requestIds":[],"data":"AQID"}`, "at least one requestId"},
		{"too many targets", fmt.Sprintf(`{"requestIds":[%s],"data":"AQID"}`, strings.Join(manyIDs, ",")), "exceeds"},
		{"oversized chunk", fmt.Sprintf(`{"requestIds":[%q],"data":%q}`, id, oversized), "chunk exceeds"},
		{"invalid base64", fmt.Sprintf(`{"requestIds":[%q],"data":"!!!"}`, id), "invalid base64"},
		{"malformed json", `{"requestIds":`, "response stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.handleResponseStream("response.streamBroadcast", tc.payload); err == nil {
				t.Fatal("expected error")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want contains %q", err, tc.want)
			}
		})
	}
}
