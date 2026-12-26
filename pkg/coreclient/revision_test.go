package coreclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func revisionReply(n int64, body string) *http.Response {
	h := make(http.Header)
	h.Set("X-Kibikv-Revision", strconv.FormatInt(n, 10))
	h.Set("Content-Type", "application/json")
	return &http.Response{Header: h, StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

func TestRevisionRejectedReceipt(t *testing.T) {
	for _, test := range []string{"mismatched", "trailing", "truncated"} {
		t.Run(test, func(t *testing.T) {
			const url = "http://local:1/clusters/orders/api/topom/group/create/auth/1"
			writes := 0
			var receipt models.OperationReceipt
			base := transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "PUT" {
					writes++
					receipt = models.OperationReceipt{ID: r.Header.Get(consoleauth.OperationHeader), ClusterIdentity: models.ClusterIdentity{Name: "orders"}, State: "committed", Revision: 106, Digest: consoleauth.OperationDigest("PUT", r.URL.RequestURI(), nil)}
					if test == "truncated" {
						resp := revisionReply(106, "{")
						resp.Header.Set(consoleauth.OperationHeader, receipt.ID)
						return resp, nil
					}
					return nil, errors.New("lost reply")
				}
				if strings.Contains(r.URL.Path, "/operations/") {
					if test == "mismatched" {
						receipt.Digest = "different"
					}
					data, _ := json.Marshal(receipt)
					if test == "trailing" {
						data = append(data, []byte("{}")...)
					}
					if test == "truncated" {
						data = nil
					}
					return revisionReply(106, string(data)), nil
				}
				if r.Header.Get(consoleauth.RevisionHeader) != "" {
					t.Error("rejected response advanced lower bound")
				}
				return revisionReply(105, "{}"), nil
			})
			pool, err := New(base, "a:1,b:2", func(*http.Request) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			r, _ := http.NewRequest("PUT", url, nil)
			res, err := pool.RoundTrip(r)
			if err != nil || res.StatusCode != 503 || writes != 1 || res.Header.Get(consoleauth.OperationHeader) != receipt.ID {
				t.Fatalf("unknown outcome lost: %v %v %d", res, err, writes)
			}
			res.Body.Close()
			read, _ := http.NewRequest("GET", url, nil)
			res, err = pool.RoundTrip(read)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
		})
	}
}

func TestRevisionFloorBeforeSigning(t *testing.T) {
	const base = "http://a:1/clusters/orders/api/topom/stats/auth"
	step := 0
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Signed") != r.URL.RequestURI()+"#"+r.Header.Get(consoleauth.RevisionHeader) {
			t.Fatal("changed after signing")
		}
		switch step {
		case 0:
			return revisionReply(105, "{}"), nil
		case 1:
			if r.URL.Query().Get("min_revision") != "105" || r.Header.Get(consoleauth.RevisionHeader) != "" {
				t.Errorf("lower bound bypassed %s %s", r.URL, r.Header.Get(consoleauth.RevisionHeader))
			}
			return revisionReply(104, "{}"), nil
		case 2:
			if r.Header.Get(consoleauth.RevisionHeader) != "105" {
				t.Error("lower bound decreased")
			}
			return revisionReply(106, "{"), nil
		default:
			if r.Header.Get(consoleauth.RevisionHeader) != "105" {
				t.Error("failed body advanced cursor")
			}
			return revisionReply(105, "{}"), nil
		}
	})
	pool, _ := New(tr, "a:1", func(r *http.Request) error {
		r.Header.Set("Signed", r.URL.RequestURI()+"#"+r.Header.Get(consoleauth.RevisionHeader))
		return nil
	})
	for i, path := range []string{"", "?min_revision=103", "", ""} {
		step = i
		r, _ := http.NewRequest("GET", base+path, nil)
		if i == 2 {
			r.Header.Set(consoleauth.RevisionHeader, "101")
		}
		res, err := pool.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if i == 1 && (res.StatusCode != 503 || !bytes.Contains(b, []byte("revision_unavailable"))) {
			t.Errorf("stale read accepted: %s", b)
		}
	}
}

func TestRevisionDirectorySwitch(t *testing.T) {
	original := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 1}
	current := original
	current.Generation++
	var replies int
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		replies++
		if r.Header.Get(consoleauth.RevisionHeader) != "" {
			t.Fatal("old revision escaped its deployment")
		}
		return revisionReply(105, "{}"), nil
	})
	pool, _ := New(base, "a:1", func(*http.Request) error { return nil })
	query := func(id models.ClusterIdentity) *http.Response {
		r, _ := http.NewRequest("GET", "http://a:1/clusters/orders/topom/model", nil)
		resp, err := pool.RoundTrip(WithCluster(r, id))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	pool.PublishDirectory(map[string]models.ClusterIdentity{"orders": original})
	late := query(original)
	pool.PublishDirectory(map[string]models.ClusterIdentity{"orders": current})
	io.ReadAll(late.Body)
	late.Body.Close()
	stale := query(original)
	if stale.StatusCode != 503 {
		t.Fatal("old origin reused")
	}
	stale.Body.Close()
	fresh := query(current)
	if fresh.StatusCode != 200 || replies != 2 {
		t.Fatal("new deployment not reachable")
	}
	io.ReadAll(fresh.Body)
	fresh.Body.Close()
	pool.PublishDirectory(map[string]models.ClusterIdentity{})
	removed := query(current)
	if removed.StatusCode != 503 || replies != 2 {
		t.Fatal("revoked entry was contacted")
	}
	removed.Body.Close()
}

func TestRevisionHistoricalReceipt(t *testing.T) {
	const base = "http://a:1/clusters/orders"
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 7}
	op := uuid.Must(uuid.NewV7()).String()
	step := 0
	tr := transportFunc(func(r *http.Request) (*http.Response, error) {
		switch step {
		case 0:
			return revisionReply(105, "{}"), nil
		case 1, 2, 3:
			if r.Header.Get(consoleauth.RevisionHeader) != "" {
				t.Error("historical lookup signed with snapshot floor")
			}
			rec := models.OperationReceipt{ID: op, ClusterIdentity: id, Revision: 103, State: "committed"}
			if step == 2 {
				rec.Generation++
				rec.Revision = 106
			}
			if step == 3 {
				rec.ID = uuid.Must(uuid.NewV7()).String()
				rec.Revision = 107
			}
			raw, _ := json.Marshal(rec)
			return revisionReply(rec.Revision, string(raw)), nil
		default:
			if r.Header.Get(consoleauth.RevisionHeader) != "105" {
				t.Error("historical or rejected receipt changed current floor")
			}
			return revisionReply(105, "{}"), nil
		}
	})
	pool, _ := New(tr, "a:1", func(*http.Request) error { return nil })
	pool.PublishDirectory(map[string]models.ClusterIdentity{"orders": id})
	for i, want := range []int{200, 200, 503, 503, 200} {
		step = i
		path := "/api/topom/stats/auth"
		if i > 0 && i < 4 {
			path = "/api/v1/operations/" + op
		}
		r, _ := http.NewRequest("GET", base+path, nil)
		res, err := pool.RoundTrip(WithCluster(r, id))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("step %d got %d want %d", i, res.StatusCode, want)
		}
	}
}

func TestRevisionDirectWriteProof(t *testing.T) {
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 9}
	for _, test := range []string{"ok", "header", "missing_op", "missing_revision", "raw", "id", "digest", "identity", "revision", "action", "wrong_ok"} {
		t.Run(test, func(t *testing.T) {
			writes, queries := 0, 0
			operation := ""
			client, _ := New(transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" {
					queries++
					if !strings.HasSuffix(r.URL.Path, "/operations/"+operation) {
						t.Fatal("wrong operation")
					}
					return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
				}
				writes++
				operation = r.Header.Get(consoleauth.OperationHeader)
				rec := models.OperationReceipt{ID: operation, ClusterIdentity: id, State: models.MoveCopy, Action: "slot-move", Digest: consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), nil), Revision: 77, Epoch: 3}
				switch test {
				case "id":
					rec.ID = uuid.NewString()
				case "identity":
					rec.Generation = 10
				case "digest":
					rec.Digest = "bad"
				case "revision":
					rec.Revision = 78
				case "action":
					rec.Action = "unknown"
				}
				b, _ := json.Marshal(rec)
				if test == "raw" {
					b = []byte(`"OK"`)
				}
				res := revisionReply(77, string(b))
				res.Header.Set(consoleauth.OperationHeader, operation)
				switch test {
				case "header":
					res.Header.Set(consoleauth.OperationHeader, uuid.NewString())
				case "missing_op":
					res.Header.Del(consoleauth.OperationHeader)
				case "missing_revision":
					res.Header.Del("X-Kibikv-Revision")
				}
				return res, nil
			}), "a:1,b:2", func(*http.Request) error { return nil })
			client.PublishDirectory(map[string]models.ClusterIdentity{id.Name: id})
			path := "/api/topom/slot-move/auth"
			if test == "wrong_ok" {
				path = "/api/topom/group/create/auth/1"
			}
			r, _ := http.NewRequest("PUT", "http://a:1/clusters/orders"+path, nil)
			res, err := client.RoundTrip(WithCluster(r, id))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			valid := test == "ok"
			if writes != 1 || res.Header.Get(consoleauth.OperationHeader) != operation ||
				valid && (res.StatusCode != 200 || queries != 0 || client.cursors[id.Name].lower != 77) ||
				!valid && (res.StatusCode != 503 || queries != 1 || client.cursors[id.Name].lower != 0) {
				t.Fatal(writes, queries, res.StatusCode)
			}
		})
	}
}

func TestRevisionEmptyAndMissingHeaders(t *testing.T) {
	step := 0
	client, _ := New(transportFunc(func(r *http.Request) (*http.Response, error) {
		switch step {
		case 0:
			return revisionReply(105, "{}"), nil
		case 1:
			return revisionReply(106, ""), nil
		case 2:
			if r.Header.Get(consoleauth.RevisionHeader) != "105" {
				t.Error("empty GET advanced revision")
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		default:
			if r.Header.Get(consoleauth.RevisionHeader) != "" {
				t.Error("diagnostics carried snapshot minimum")
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}
	}), "a:1", func(*http.Request) error { return nil })
	for i, path := range []string{"model", "model", "model", "leadership/overview/auth"} {
		step = i
		req, _ := http.NewRequest("GET", "http://a:1/clusters/orders/api/topom/"+path, nil)
		res, err := client.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(res.Body)
		res.Body.Close()
		if (res.StatusCode == 503) != (i == 2) {
			t.Error(i, res.StatusCode)
		}
	}
}

func TestRevisionTaskAfterLostResponse(t *testing.T) {
	for _, action := range []string{"tasks/create", "tasks/delete"} {
		op := ""
		writes, queries := 0, 0
		const task = `{"action":"create"}`
		const path = "/clusters/orders/api/topom/tasks/auth"
		base := transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == "PUT" {
				op = r.Header.Get(consoleauth.OperationHeader)
				writes++
				return nil, errors.New("connection lost")
			}
			queries++
			if !strings.HasSuffix(r.URL.Path, "/operations/"+op) {
				t.Fatal(r.URL)
			}
			rec := models.OperationReceipt{ID: op, ClusterIdentity: models.ClusterIdentity{Name: "orders"}, Action: action, Digest: consoleauth.OperationDigest("PUT", path, []byte(task)), State: "committed", Revision: 105}
			raw, _ := json.Marshal(rec)
			return revisionReply(105, string(raw)), nil
		})
		pool, _ := New(base, "a:1,b:2", func(*http.Request) error { return nil })
		r, _ := http.NewRequest("PUT", "http://a:1"+path, strings.NewReader(task))
		res, err := pool.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		var got models.OperationReceipt
		err = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		if writes != 1 || queries != 1 || res.Header.Get(consoleauth.OperationHeader) != op {
			t.Fatal(writes, queries)
		}
		if action == "tasks/create" {
			if res.StatusCode != 200 || err != nil || got.ID != op || got.Action != action || got.Revision != 105 {
				t.Fatal(res.StatusCode, got, err)
			}
		} else if res.StatusCode != 503 {
			t.Fatal("wrong action", res.StatusCode)
		}
	}
}

func TestRevisionPersistentModel(t *testing.T) {
	id := models.ClusterIdentity{ID: uuid.NewString(), Generation: 1, Name: "orders"}
	for _, mode := range []string{"legacy", "modern", "lease", "foreign"} {
		pool, _ := New(transportFunc(func(r *http.Request) (*http.Response, error) {
			h := make(http.Header)
			data := []byte(`"OK"`)
			if r.Method == "GET" {
				model := models.Topom{ProductName: id.Name, ClusterID: id.ID, Generation: 1, OwnerID: "owner"}
				if mode == "foreign" {
					model.ProductName = "payments"
				}
				data, _ = json.Marshal(model)
			} else if mode == "lease" {
				h.Set(consoleauth.ModeHeader, models.ManagedLease)
			} else if mode == "modern" {
				h.Set(consoleauth.ModeHeader, models.ManagedPersistent)
			}
			return &http.Response{Header: h, StatusCode: 200, ContentLength: int64(len(data)), Body: io.NopCloser(bytes.NewReader(data))}, nil
		}), "a:1", func(*http.Request) error { return nil })
		for _, method := range []string{"GET", "PUT"} {
			path := map[string]string{"GET": "model", "PUT": "group/create/test/1"}[method]
			r, _ := http.NewRequest(method, "http://a:1/clusters/orders/api/topom/"+path, nil)
			res, err := pool.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			io.ReadAll(res.Body)
			res.Body.Close()
			if (res.StatusCode == 503) != (method == "PUT" && (mode == "lease" || mode == "foreign")) {
				t.Fatal(method, mode, res.StatusCode)
			}
		}
	}
}

// 老节点的无回执写入只允许依赖当前地址最近一次完整的持久模型。
// 故意让一次较早的模型读取在更晚的模式变化之后才读完。
func TestRevisionPersistentScope(t *testing.T) {
	id := models.ClusterIdentity{ID: uuid.NewString(), Generation: 1, Name: "orders"}
	valid, _ := json.Marshal(models.Topom{ProductName: id.Name, ClusterID: id.ID, Generation: 1, OwnerID: "owner"})
	for _, kind := range []string{"address", "expired", "bad_type", "truncated", "changed", "late", "ambiguous", "bound"} {
		t.Run(kind, func(t *testing.T) {
			var header http.Header
			body := valid
			pool, _ := New(transportFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{Header: header.Clone(), StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
			}), "a:1", func(*http.Request) error { return nil })
			model := func() io.ReadCloser {
				req, _ := http.NewRequest("GET", "http://a:1/clusters/orders/api/topom/model", nil)
				res, err := pool.RoundTrip(req)
				if err != nil || res.StatusCode != 200 {
					t.Fatal("read model", err)
				}
				return res.Body
			}
			consume := func(b io.ReadCloser) {
				defer b.Close()
				if _, err := io.Copy(io.Discard, b); err != nil {
					t.Fatal(err)
				}
			}
			consume(model())
			c := pool.cursors["orders"]
			if !pool.persistent(c, pool.modelAtWrite(c, "a:1"), nil) {
				t.Fatal("baseline missing")
			}
			addr := "a:1"
			switch kind {
			case "address":
				addr = "b:2"
			case "expired":
				c.model.until = time.Now().Add(-time.Second)
			case "bound":
				pool.PublishDirectory(map[string]models.ClusterIdentity{id.Name: id})
			case "bad_type":
				body = []byte(`["invalid"]`)
				consume(model())
			case "truncated":
				body = valid[:len(valid)-1]
				consume(model())
			case "changed", "late", "ambiguous":
				older := model()
				header = make(http.Header)
				header.Set(consoleauth.ModeHeader, models.ManagedLease)
				if kind == "ambiguous" {
					header.Add(consoleauth.ModeHeader, models.ManagedPersistent)
				}
				consume(model())
				if kind == "late" {
					consume(older)
				} else {
					older.Close()
				}
			}
			if pool.persistent(c, pool.modelAtWrite(c, addr), nil) {
				t.Fatal("stale model allowed a write without receipt")
			}
		})
	}
}

// 写发出之后才取得的持久模式证据，不得用来确认这次更早的写。
func TestRevisionLatePersistentWrite(t *testing.T) {
	for _, kind := range []string{"first", "replaced", "pending"} {
		t.Run(kind, func(t *testing.T) {
			submitted := make(chan string, 1)
			open := make(chan struct{})
			var writes, queries int
			data, _ := json.Marshal(models.Topom{ClusterID: uuid.NewString(), ProductName: "orders", Generation: 1, OwnerID: "owner"})
			pool, _ := New(transportFunc(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, data
				switch {
				case r.Method == "PUT":
					writes++
					submitted <- r.Header.Get(consoleauth.OperationHeader)
					select {
					case <-open:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					body = []byte(`"OK"`)
				case strings.Contains(r.URL.Path, "/operations/"):
					queries++
					status = http.StatusNotFound
					body = nil
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
			}), "a:1,b:2", func(*http.Request) error { return nil })
			request := func(method, path string) (*http.Response, error) {
				// 固定本轮首地址以模拟同一进程。后备地址只可用来核对原操作。
				pool.mu.Lock()
				pool.next = 0
				pool.mu.Unlock()
				r, _ := http.NewRequestWithContext(t.Context(), method, "http://a:1/clusters/orders/api/topom/"+path, nil)
				return pool.RoundTrip(r)
			}
			model := func() *http.Response {
				v, err := request("GET", "model")
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			read := func(v *http.Response) {
				defer v.Body.Close()
				if _, err := io.Copy(io.Discard, v.Body); err != nil {
					t.Fatal(err)
				}
			}
			var pending *http.Response
			if kind == "replaced" {
				read(model())
			}
			if kind == "pending" {
				pending = model()
			}
			done := make(chan struct{})
			var res *http.Response
			var err error
			go func() { defer close(done); res, err = request("PUT", "group/create/test/1") }()
			var op string
			select {
			case op = <-submitted:
			case <-time.After(2 * time.Second):
				t.Fatal("write never submitted")
			}
			if pending == nil {
				pending = model()
			}
			read(pending)
			close(open)
			<-done
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if writes != 1 || queries != 1 || op == "" || res.Header.Get(consoleauth.OperationHeader) != op || res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("X-Kibikv-Outcome") != "unknown" {
				t.Fatalf("late model accepted write: status=%d writes=%d queries=%d", res.StatusCode, writes, queries)
			}
		})
	}
}
