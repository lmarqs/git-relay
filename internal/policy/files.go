package policy

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
)

const (
	reposFolder = "repos"
	libFolder   = "lib"

	extension  = ".rego"
	testSuffix = "_test"
)

// decisions are the folders that answer a question.
var decisions = []string{reposFolder, "branches", "tags", "dolt"}

// modules are parsed files by name, such as "tags/releases.rego".
type modules map[string]*ast.Module

func isTest(file string) bool { return strings.HasSuffix(file, testSuffix+extension) }

func isRule(file string) bool { return strings.HasSuffix(file, extension) && !isTest(file) }

// parseFolders parses the wanted files of each folder in dir. It refuses files that
// would otherwise be left out without a word, and hidden ones it skips.
func parseFolders(dir string, wanted func(file string) bool) (map[string]modules, error) {
	entries, err := visible(dir)
	if err != nil {
		return nil, err
	}
	folders := map[string]modules{}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case !entry.IsDir() && strings.HasSuffix(name, extension):
			return nil, fmt.Errorf("%s: is in no folder; the folders are %s", name, folderNames())
		case !entry.IsDir():
			continue
		case name != libFolder && !slices.Contains(decisions, name):
			return nil, fmt.Errorf("%s: unknown folder; the folders are %s", name, folderNames())
		}
		if folders[name], err = parseFolder(dir, name, wanted); err != nil {
			return nil, err
		}
	}
	return folders, nil
}

func folderNames() string { return strings.Join(append(slices.Clone(decisions), libFolder), ", ") }

func parseFolder(dir, folder string, wanted func(file string) bool) (modules, error) {
	entries, err := visible(filepath.Join(dir, folder))
	if err != nil {
		return nil, err
	}
	parsed := modules{}
	for _, entry := range entries {
		name := path.Join(folder, entry.Name())
		if entry.IsDir() {
			return nil, fmt.Errorf("%s: is a folder in a folder, which is not read", name)
		}
		if !wanted(name) {
			continue
		}
		if parsed[name], err = parseFile(dir, folder, name); err != nil {
			return nil, err
		}
	}
	return parsed, nil
}

// visible follows links, which os.ReadDir does not.
func visible(dir string) ([]os.FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var infos []os.FileInfo
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		infos = append(infos, info)
	}
	return infos, nil
}

func parseFile(dir, folder, name string) (*ast.Module, error) {
	content, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	module, err := ast.ParseModuleWithOpts(name, string(content), ast.ParserOptions{
		Capabilities:      capabilities(),
		ProcessAnnotation: true,
		RegoVersion:       ast.RegoV1,
	})
	if err != nil {
		return nil, err
	}
	want := "relay." + folder
	if isTest(name) {
		want += testSuffix
	}
	if got := strings.TrimPrefix(module.Package.Path.String(), "data."); got != want {
		return nil, fmt.Errorf("%s: package %s must be %s", module.Package.Location, got, want)
	}
	return module, nil
}

// checkDeny makes sure that the folder decides, and that its files add up: only
// the members of a set do.
func checkDeny(folder string, rules modules) error {
	defined := false
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		for _, rule := range rules[name].Rules {
			ref := rule.Head.Ref()
			if !ref[0].Equal(ast.VarTerm("deny")) {
				continue
			}
			if len(ref) > 1 || rule.Head.RuleKind() != ast.MultiValue {
				return fmt.Errorf("%s: deny must be a set: write deny contains \"reason\" if ...", rule.Location)
			}
			defined = true
		}
	}
	if !defined {
		return fmt.Errorf("%s: no file defines deny; without the folder, everything it decides is refused", folder)
	}
	return nil
}
