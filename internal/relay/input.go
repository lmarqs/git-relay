package relay

import "strings"

// RepoInput and RefInput are what the policy's folders are asked with, as
// internal/policy/openapi.yaml defines them. A list is never nil: the policy takes
// no null.
type RepoInput struct {
	Actor     Named    `json:"actor"`
	Operation string   `json:"operation"`
	Repo      RepoName `json:"repo"`
	Remote    Remote   `json:"remote"`
	OnServer  bool     `json:"on_server"`
}

type RefInput struct {
	Actor         Named                  `json:"actor"`
	Action        string                 `json:"action"`
	Repo          RepoName               `json:"repo"`
	Remote        Remote                 `json:"remote"`
	Ref           Ref                    `json:"ref"`
	Target        Named                  `json:"target"`
	DefaultBranch Named                  `json:"default_branch"`
	Before        Tip                    `json:"before"`
	After         Tip                    `json:"after"`
	Annotations   []Annotation           `json:"annotations"`
	Commits       []Commit               `json:"commits"`
	Files         []File                 `json:"files"`
	Merge         MergeResult            `json:"merge"`
	Checks        map[string]CheckResult `json:"checks"`
}

type Named struct {
	Name string `json:"name"`
}

type RepoName struct {
	Owner Named  `json:"owner"`
	Name  string `json:"name"`
}

// RepoNamed splits name at its last slash.
func RepoNamed(name string) RepoName {
	at := strings.LastIndex(name, "/")
	return RepoName{Owner: Named{name[:max(at, 0)]}, Name: name[at+1:]}
}

func (r RepoName) String() string { return r.Owner.Name + "/" + r.Name }

// Remote is a repository on another host; the zero Remote is none.
type Remote struct {
	Host string   `json:"host"`
	Repo RepoName `json:"repo"`
}

type Ref struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// CommitRef names a commit, "" for none.
type CommitRef struct {
	ID string `json:"id"`
}

// Tip is what a ref holds, and the commit that leads to.
type Tip struct {
	ID     string    `json:"id"`
	Commit CommitRef `json:"commit"`
}

// Annotation is one tag object.
type Annotation struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Tagger  Person `json:"tagger"`
	Message string `json:"message"`
}

type Person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Commit is one commit of a push. New is for relay to say.
type Commit struct {
	ID      string      `json:"id"`
	New     bool        `json:"new"`
	Parents []CommitRef `json:"parents"`
	Author  Person      `json:"author"`
	Message string      `json:"message"`
}

// Why a File is listed.
const (
	FromCommit       = "commit"
	FromMergePreview = "merge_preview"
	FromCleanMerge   = "clean_merge"
)

type File struct {
	Path     string    `json:"path"`
	Source   string    `json:"source"`
	Action   string    `json:"action"`
	Conflict bool      `json:"conflict"`
	Before   FileState `json:"before"`
	After    FileState `json:"after"`
	Commit   CommitRef `json:"commit"`
}

// FileState is one side of a File; the zero FileState is no file.
type FileState struct {
	Type       string `json:"type"`
	Executable bool   `json:"executable"`
	ID         string `json:"id"`
	Size       int64  `json:"size"`
}

// What came of trying a merge.
const (
	MergeNone     = "none" // nothing was merged
	MergeClean    = "clean"
	MergeConflict = "conflict"
)

type MergeResult struct {
	Status string `json:"status"`
}

type CheckResult struct {
	Findings []CheckFinding `json:"findings"`
}

type CheckFinding struct {
	ID      string    `json:"id"`
	Rule    CheckRule `json:"rule"`
	Message string    `json:"message"`
	Path    string    `json:"path"`
	Commit  CommitRef `json:"commit"`
}

type CheckRule struct {
	ID string `json:"id"`
}

func checkResult(findings []Finding) CheckResult {
	result := CheckResult{Findings: []CheckFinding{}}
	for _, f := range findings {
		result.Findings = append(result.Findings, CheckFinding{
			ID: f.ID, Rule: CheckRule{f.Rule}, Message: f.Message, Path: f.Path, Commit: CommitRef{f.Commit},
		})
	}
	return result
}
