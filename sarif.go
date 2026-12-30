package gitdisarm

import (
	"encoding/json"
	"io"
	"net/url"
	"path"
	"path/filepath"
	"strconv"

	"github.com/polycratia/gitdisarm/catalog"
)

// embeddedRule is the one SARIF rule that is no catalog family: an embedded
// bare repository is a directory, not a configuration key.
const embeddedRule = "embedded-bare"

var sarifRules = []sarifRule{
	{ID: string(catalog.FamilyCore), ShortDescription: sarifText{"A core setting names a program git runs"}},
	{ID: string(catalog.FamilyPager), ShortDescription: sarifText{"The configuration names a pager git pipes its output into"}},
	{ID: string(catalog.FamilyEditor), ShortDescription: sarifText{"The configuration names an editor git opens"}},
	{ID: string(catalog.FamilyDiff), ShortDescription: sarifText{"The configuration names a program git runs to diff files"}},
	{ID: string(catalog.FamilyFilter), ShortDescription: sarifText{"The configuration names a filter git runs on file contents"}},
	{ID: string(catalog.FamilyMerge), ShortDescription: sarifText{"The configuration names a program git runs to merge files"}},
	{ID: string(catalog.FamilyCredential), ShortDescription: sarifText{"The configuration names a credential helper git runs"}},
	{ID: string(catalog.FamilyAlias), ShortDescription: sarifText{"An alias expands to a shell command"}},
	{ID: string(catalog.FamilySigning), ShortDescription: sarifText{"The configuration names a program git runs for signatures"}},
	{ID: string(catalog.FamilyHooks), ShortDescription: sarifText{"The repository brings hooks git runs"}},
	{ID: embeddedRule, ShortDescription: sarifText{"The work tree holds a bare repository git discovery would open"}},
}

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool        sarifTool         `json:"tool"`
	Invocations []sarifInvocation `json:"invocations"`
	Results     []sarifResult     `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID               string    `json:"id"`
	ShortDescription sarifText `json:"shortDescription"`
}

type sarifText struct {
	Text string `json:"text"`
}

type sarifInvocation struct {
	ExecutionSuccessful bool                `json:"executionSuccessful"`
	Notifications       []sarifNotification `json:"toolExecutionNotifications,omitempty"`
}

type sarifNotification struct {
	Level   string    `json:"level"`
	Message sarifText `json:"message"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	Level     string          `json:"level"`
	Message   sarifText       `json:"message"`
	Locations []sarifLocation `json:"locations"`
}

type sarifLocation struct {
	Physical sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	Artifact sarifArtifact `json:"artifactLocation"`
	Region   *sarifRegion  `json:"region,omitempty"`
}

type sarifArtifact struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
}

// WriteSARIF writes the report as a SARIF 2.1.0 log, with one rule per catalog
// family and one for embedded bare repositories. Problems become error
// notifications of a run that did not succeed, so that an untrusted directory
// with no findings does not read as a clean one.
func (r Report) WriteSARIF(w io.Writer) error {
	invocation := sarifInvocation{ExecutionSuccessful: len(r.Problems) == 0}
	for _, p := range r.Problems {
		invocation.Notifications = append(invocation.Notifications, sarifNotification{
			Level:   "error",
			Message: sarifText{p},
		})
	}

	// SARIF tells an empty list, nothing found, from null, nothing looked for.
	results := []sarifResult{}
	for _, f := range r.Findings {
		text := f.Key
		if f.Line > 0 {
			text += " = " + strconv.Quote(f.Value)
		}
		text += ": " + f.Reason + "; disarm: " + f.Disarm
		results = append(results, newSARIFResult(string(f.Family), text, artifactURI(r.Dir, f.File), f.Line))
	}
	for _, e := range r.Embedded {
		text := e.Path + ": a bare repository in the work tree, which git discovery would open"
		if e.Unread != "" {
			text += "; its programs could not be listed: " + e.Unread
		}
		text += "; disarm: " + e.Disarm
		// A location is a file, and HEAD is one every such repository has.
		head := url.URL{Path: path.Join(filepath.ToSlash(e.Path), "HEAD")}
		results = append(results, newSARIFResult(embeddedRule, text, head.String(), 0))
	}

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:           "gitdisarm",
				InformationURI: "https://github.com/polycratia/gitdisarm",
				Rules:          sarifRules,
			}},
			Invocations: []sarifInvocation{invocation},
			Results:     results,
		}},
	})
}

func newSARIFResult(rule, text, uri string, line int) sarifResult {
	at := sarifPhysical{Artifact: sarifArtifact{URI: uri}}
	if line > 0 {
		at.Region = &sarifRegion{StartLine: line}
	}
	return sarifResult{
		RuleID:    rule,
		Level:     "error",
		Message:   sarifText{text},
		Locations: []sarifLocation{{Physical: at}},
	}
}

// artifactURI names a file relative to the checkout, or by a file: URI when it
// lies outside, as an included file may.
func artifactURI(dir, file string) string {
	rel, err := filepath.Rel(dir, file)
	if err != nil || !filepath.IsLocal(rel) {
		outside := url.URL{Scheme: "file", Path: filepath.ToSlash(file)}
		return outside.String()
	}
	inside := url.URL{Path: filepath.ToSlash(rel)}
	return inside.String()
}
