package migration

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/shake/client"
	"testing"
)

func TestResumeCoverage(t *testing.T) {
	info := "master_replid:a\nrepl_backlog_active:1\nrepl_backlog_first_byte_offset:100\nmaster_repl_offset:140\nrepl_backlog_histlen:41\n"
	for _, offset := range []int64{99, 100, 140} {
		if !resumeCovered(info, "a", offset) {
			t.Fatal(offset)
		}
	}
	if resumeCovered(info, "a", 98) || resumeCovered(info, "a", 141) || resumeCovered(info, "b", 100) || resumeCovered(info, "", -1) {
		t.Fatal("invalid range or id")
	}
	for _, change := range []string{"active:1", "histlen:41", "offset:100", "offset:140"} {
		if resumeCovered(strings.ReplaceAll(info, change, ""), "a", 100) {
			t.Fatal(change)
		}
	}
}
func TestResumePolicy(t *testing.T) {
	s := Spec{ID: "test", Name: "test", Mode: ModeSync, Source: Endpoint{Kind: EndpointStandalone, Address: "127.0.0.1:6000"}, Target: Endpoint{Kind: EndpointStandalone, Address: "127.0.0.1:6001"}}
	s.Advanced.SourceReconnectAttempts = 5
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for i, change := range []func(*Spec){
		func(v *Spec) { v.Advanced.SourceReconnectAttempts = -1 },
		func(v *Spec) { v.Advanced.SourceReconnectAttempts = 6 },
		func(v *Spec) { v.Mode = ModeScan },
		func(v *Spec) { v.Mode = ModeRDB },
		func(v *Spec) { v.Source.PreferReplica = true },
		func(v *Spec) { v.Target.Kind = EndpointCluster },
	} {
		v := s
		change(&v)
		if v.Validate() == nil {
			t.Fatal(i)
		}
	}
}

func TestResumeRejectsUnprovenContinuation(t *testing.T) {
	for _, reply := range []string{"CONTINUE", "CONTINUE other", "FULLRESYNC a 101"} {
		t.Run(reply, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			address := listener.Addr().String()
			proof := make(chan bool, 1)
			go func() {
				sent := false
				defer func() { proof <- sent }()
				for _, id := range []string{"target", "source"} {
					conn, e := listener.Accept()
					if e != nil {
						return
					}
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(2 * time.Second))
					c := client.NewStream(conn)
					steps := [][2]string{
						{"[INFO server]", "run_id:" + id + "\r\n"},
						{"[INFO replication]", "role:master\r\nmaster_replid:a\r\nrepl_backlog_active:1\r\nrepl_backlog_first_byte_offset:100\r\nmaster_repl_offset:101\r\nrepl_backlog_histlen:2\r\n"},
						{"[REPLCONF CAPA psync2]", "OK"},
						{"[PSYNC a 101]", reply},
					}
					if id == "target" {
						steps = steps[:2]
					}
					for i, s := range steps {
						v, e := c.Receive()
						if e != nil || fmt.Sprint(v) != s[0] {
							return
						}
						if i < 2 {
							fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(s[1]), s[1])
						} else {
							fmt.Fprintf(conn, "+%s\r\n", s[1])
						}
					}
					sent = id == "source"
					conn.Close()
				}
			}()
			n := func(id string) nodes { return nodes{addresses: []string{address}, identities: []string{id}} }
			c, _, err := sourceReconnector(&Spec{}, n("source"), n("target"))(context.Background(), address, "a", 100)
			listener.Close()
			if !<-proof || c != nil || err == nil || !strings.Contains(err.Error(), "refused exact partial") {
				t.Fatal(c, err)
			}
		})
	}
}
