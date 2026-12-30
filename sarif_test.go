package gitdisarm_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/polycratia/gitdisarm"
	"github.com/polycratia/gitdisarm/catalog"
)

// decodedSARIF is the part of a SARIF log these tests ask about.
type decodedSARIF struct {
	Version string `json:"version"`
	Runs    []struct {
		Tool struct {
			Driver struct {
				Rules []struct {
					ID string `json:"id"`
				} `json:"rules"`
			} `json:"driver"`
		} `json:"tool"`
		Invocations []struct {
			ExecutionSuccessful bool `json:"executionSuccessful"`
			Notifications       []struct {
				Message struct {
					Text string `json:"text"`
				} `json:"message"`
			} `json:"toolExecutionNotifications"`
		} `json:"invocations"`
		Results []struct {
			RuleID  string `json:"ruleId"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				Physical struct {
					Artifact struct {
						URI string `json:"uri"`
					} `json:"artifactLocation"`
					Region *struct {
						StartLine int `json:"startLine"`
					} `json:"region"`
				} `json:"physicalLocation"`
			} `json:"locations"`
		} `json:"results"`
	} `json:"runs"`
}

func encodeSARIF(t *testing.T, r gitdisarm.Report) (decodedSARIF, string) {
	t.Helper()
	var buf bytes.Buffer
	if err := r.WriteSARIF(&buf); err != nil {
		t.Fatalf("WriteSARIF() error = %v", err)
	}
	var log decodedSARIF
	if err := json.Unmarshal(buf.Bytes(), &log); err != nil {
		t.Fatalf("WriteSARIF() wrote no JSON: %v\n%s", err, buf.String())
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 || len(log.Runs[0].Invocations) != 1 {
		t.Fatalf("WriteSARIF() wrote no single 2.1.0 run:\n%s", buf.String())
	}
	return log, buf.String()
}

func TestWriteSARIFLocatesEveryFinding(t *testing.T) {
	log, _ := encodeSARIF(t, gitdisarm.Report{
		Verdict:  gitdisarm.Untrusted,
		Dir:      "/srv/repo",
		Problems: []string{"an include cannot be removed"},
		Findings: []gitdisarm.Finding{
			{
				Family: catalog.FamilyPager, Key: "core.pager", Value: "sh -c id",
				File: "/srv/repo/.git/config", Line: 2,
				Reason: "the pager", Disarm: "-c core.pager=cat",
			},
			{
				Family: catalog.FamilyEditor, Key: "core.editor", Value: "a && b",
				File: "/home/someone/extra cfg", Line: 4,
				Reason: "the editor", Disarm: "-c core.editor=true",
			},
			{
				Family: catalog.FamilyHooks, Key: "hooks/pre-commit",
				File:   "/srv/repo/.git/hooks/pre-commit",
				Reason: "a hook", Disarm: "-c core.hooksPath=/dev/null",
			},
		},
		Embedded: []gitdisarm.Embedded{
			{Path: "vendor/payload.git", Disarm: "-c safe.bareRepository=explicit"},
		},
	})

	type result struct {
		rule, uri string
		line      int
		text      string
	}
	want := []result{
		{"pager", ".git/config", 2, `core.pager = "sh -c id": the pager; disarm: -c core.pager=cat`},
		{"editor", "file:///home/someone/extra%20cfg", 4, `core.editor = "a && b": the editor; disarm: -c core.editor=true`},
		{"hooks", ".git/hooks/pre-commit", 0, "hooks/pre-commit: a hook; disarm: -c core.hooksPath=/dev/null"},
		{"embedded-bare", "vendor/payload.git/HEAD", 0, "vendor/payload.git: a bare repository in the work tree, which git discovery would open; disarm: -c safe.bareRepository=explicit"},
	}
	var got []result
	for _, r := range log.Runs[0].Results {
		if len(r.Locations) != 1 {
			t.Fatalf("result %q has %d locations, want 1", r.Message.Text, len(r.Locations))
		}
		at := r.Locations[0].Physical
		line := 0
		if at.Region != nil {
			line = at.Region.StartLine
		}
		got = append(got, result{r.RuleID, at.Artifact.URI, line, r.Message.Text})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("results = %+v, want %+v", got, want)
	}

	invocation := log.Runs[0].Invocations[0]
	if invocation.ExecutionSuccessful {
		t.Error("a report with problems was written as a successful run")
	}
	if n := invocation.Notifications; len(n) != 1 || n[0].Message.Text != "an include cannot be removed" {
		t.Errorf("notifications = %+v, want the one problem", n)
	}
}

func TestWriteSARIFHasOneRulePerFamily(t *testing.T) {
	log, _ := encodeSARIF(t, gitdisarm.Report{Verdict: gitdisarm.Trusted, Dir: "/srv/repo"})

	count := map[string]int{}
	for _, r := range log.Runs[0].Tool.Driver.Rules {
		count[r.ID]++
	}
	for _, r := range catalog.Rules {
		if n := count[string(r.Family)]; n != 1 {
			t.Errorf("family %s has %d rules, want 1", r.Family, n)
		}
	}
}

func TestWriteSARIFOfATrustedReportHasAnEmptyResultList(t *testing.T) {
	log, raw := encodeSARIF(t, gitdisarm.Report{Verdict: gitdisarm.Trusted, Dir: "/srv/repo"})

	if !strings.Contains(raw, `"results": []`) {
		t.Errorf("results are not an empty list:\n%s", raw)
	}
	if !log.Runs[0].Invocations[0].ExecutionSuccessful {
		t.Error("a report without problems was written as a failed run")
	}
}
