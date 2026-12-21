package jenkins

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNodeFromLog(t *testing.T) {
	logs := map[string]string{
		"/job/a/1/consoleText": "Started by user x\n[Pipeline] node\nRunning on agent-7 in /home/jenkins/workspace/a\n",
		"/job/a/2/consoleText": "Started by timer\nRunning on Jenkins in /var/jenkins_home/workspace/a\n",
		"/job/a/3/consoleText": "Started by user x\nno node block here\n",
		"/job/a/4/consoleText": "Running on first in /w\n" + strings.Repeat("x", 40<<10) + "\nRunning on second in /w\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l, ok := logs[r.URL.Path]; ok {
			_, _ = w.Write([]byte(l))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		node string
		ok   bool
	}{{"/job/a/1", "agent-7", true}, {"/job/a/2", "", true}, {"/job/a/3", "", false}, {"/job/a/4", "first", true}}
	for _, tc := range cases {
		node, ok, err := c.NodeFromLog(context.Background(), tc.path)
		if err != nil || node != tc.node || ok != tc.ok {
			t.Errorf("%s: got (%q, %v, %v), want (%q, %v)", tc.path, node, ok, err, tc.node, tc.ok)
		}
	}
	if _, _, err := c.NodeFromLog(context.Background(), "/job/a/9"); err != ErrNotFound {
		t.Errorf("missing log: %v, want ErrNotFound", err)
	}
}
