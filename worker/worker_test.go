package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

type handlerTransport struct {
	handler http.Handler
}

func (transport handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	transport.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestRegisterAndHeartbeat(t *testing.T) {
	const expectedID = "f4af669f-f14e-4f49-977b-1b4f347efeb0"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /workers/register", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(workerMessage{WorkerID: expectedID})
	})
	mux.HandleFunc("POST /workers/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var message workerMessage
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil || message.WorkerID != expectedID {
			http.Error(w, "invalid worker", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	client := &http.Client{Transport: handlerTransport{handler: mux}}

	id, err := register(client, "http://manager")
	if err != nil || id != expectedID {
		t.Fatalf("registration returned worker %s, error %v", id, err)
	}
	if ok, err := heartbeat(client, "http://manager", id, ""); err != nil || !ok {
		t.Fatalf("idle heartbeat returned %t, error %v", ok, err)
	}
}

func TestCompleteRunUpdatesWorkerAssignment(t *testing.T) {
	const workerID = "f4af669f-f14e-4f49-977b-1b4f347efeb0"
	const runID = "cc2c335c-cca4-4a0d-9ed3-10f493f791c0"
	for _, test := range []struct {
		name       string
		reportedID string
		status     int
		wantRunID  string
		wantError  bool
	}{
		{"completed", runID, http.StatusNoContent, "", false},
		{"ownership lost", runID, http.StatusConflict, "", false},
		{"manager unavailable", runID, http.StatusServiceUnavailable, runID, true},
		{"old completion", "bd33c104-e341-4ce7-86db-d267ef506529", 0, runID, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := worker{id: workerID, runID: runID}
			called := false
			handler := http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
				called = true
				var message workerMessage
				if r.Method != http.MethodPost || r.URL.Path != "/workers/complete-run" ||
					json.NewDecoder(r.Body).Decode(&message) != nil || message.WorkerID != workerID || message.RunID != runID {
					t.Fatalf("unexpected completion request: %s %s with %+v", r.Method, r.URL.Path, message)
				}
				response.WriteHeader(test.status)
			})
			client := &http.Client{Transport: handlerTransport{handler: handler}}
			err := w.completeRun(client, "http://manager", test.reportedID)
			if w.runID != test.wantRunID || (err != nil) != test.wantError || called != (test.status != 0) {
				t.Fatalf("completion left worker with run %q, error %v, request sent %t", w.runID, err, called)
			}
		})
	}
}

func TestRetryCompletionAfterConnectionDropsBeforeDelivery(t *testing.T) {
	const workerID = "f4af669f-f14e-4f49-977b-1b4f347efeb0"
	const runID = "cc2c335c-cca4-4a0d-9ed3-10f493f791c0"
	w := worker{id: workerID, runID: runID}

	managerCalls := 0
	manager := handlerTransport{handler: http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
		managerCalls++
		response.WriteHeader(http.StatusNoContent)
	})}
	var attempts []workerMessage
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Path != "/workers/complete-run" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		body, err := req.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		defer body.Close()
		var message workerMessage
		if err := json.NewDecoder(body).Decode(&message); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts, message)
		if len(attempts) == 1 {
			req.Body.Close()
			return nil, net.ErrClosed
		}
		return manager.RoundTrip(req)
	})}

	err := w.completeRun(client, "http://manager", runID)
	if !errors.Is(err, net.ErrClosed) || w.runID != runID || managerCalls != 0 {
		t.Fatalf("first attempt left run %q, error %v, and %d manager calls", w.runID, err, managerCalls)
	}
	if err := w.completeRun(client, "http://manager", w.runID); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	want := workerMessage{WorkerID: workerID, RunID: runID}
	if len(attempts) != 2 || attempts[0] != want || attempts[1] != want || managerCalls != 1 {
		t.Fatalf("expected two attempts with %+v and one delivery, got %+v and %d deliveries", want, attempts, managerCalls)
	}
	if w.runID != "" {
		t.Fatalf("worker still assigned to %q after successful retry", w.runID)
	}
}

func TestPollWorkTracksAssignment(t *testing.T) {
	const workerID = "f4af669f-f14e-4f49-977b-1b4f347efeb0"
	const firstRun = "cc2c335c-cca4-4a0d-9ed3-10f493f791c0"
	const nextRun = "bd33c104-e341-4ce7-86db-d267ef506529"
	const heartbeatPath = "/workers/heartbeat"
	const workPath = "/workers/request-work"

	type exchange struct {
		path    string
		runID   string
		status  int
		payload string
	}
	ticks := []struct {
		name      string
		calls     []exchange
		wantRun   string
		wantError bool
	}{
		{
			name: "idle queue",
			calls: []exchange{
				{heartbeatPath, "", http.StatusNoContent, ""},
				{workPath, "", http.StatusNoContent, ""},
			},
		},
		{
			name: "receive assignment",
			calls: []exchange{
				{heartbeatPath, "", http.StatusNoContent, ""},
				{workPath, "", http.StatusOK, `{"run_id":"` + firstRun + `"}`},
			},
			wantRun: firstRun,
		},
		{
			name:    "retain assignment",
			calls:   []exchange{{heartbeatPath, firstRun, http.StatusOK, `{"owns_run":true}`}},
			wantRun: firstRun,
		},
		{
			name:      "retain assignment when heartbeat fails",
			calls:     []exchange{{heartbeatPath, firstRun, http.StatusServiceUnavailable, ""}},
			wantRun:   firstRun,
			wantError: true,
		},
		{
			name: "discard assignment even if requesting new work fails",
			calls: []exchange{
				{heartbeatPath, firstRun, http.StatusOK, `{"owns_run":false}`},
				{workPath, "", http.StatusServiceUnavailable, ""},
			},
			wantError: true,
		},
		{
			name: "receive replacement assignment",
			calls: []exchange{
				{heartbeatPath, "", http.StatusNoContent, ""},
				{workPath, "", http.StatusOK, `{"run_id":"` + nextRun + `"}`},
			},
			wantRun: nextRun,
		},
	}

	poller := worker{id: workerID}
	for _, tick := range ticks {
		t.Run(tick.name, func(t *testing.T) {
			calls := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls >= len(tick.calls) {
					t.Fatalf("unexpected request to %s", r.URL.Path)
				}
				want := tick.calls[calls]
				calls++
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				sentRun, hasRun := body["run_id"]
				if r.Method != http.MethodPost || r.URL.Path != want.path ||
					body["worker_id"] != workerID || sentRun != want.runID || hasRun != (want.runID != "") {
					t.Fatalf("request %d was %s %s with %v, want POST %s with run %q", calls, r.Method, r.URL.Path, body, want.path, want.runID)
				}
				if r.URL.Path == workPath && poller.runID != "" {
					t.Fatalf("requested work while still assigned to %s", poller.runID)
				}
				w.WriteHeader(want.status)
				if want.payload != "" {
					_, _ = w.Write([]byte(want.payload))
				}
			})
			client := &http.Client{Transport: handlerTransport{handler: handler}}
			err := poller.pollWork(client, "http://manager")
			if poller.runID != tick.wantRun || (err != nil) != tick.wantError || calls != len(tick.calls) {
				t.Fatalf("poll left worker with run %q, error %v, after %d of %d expected requests", poller.runID, err, calls, len(tick.calls))
			}
		})
	}
}
