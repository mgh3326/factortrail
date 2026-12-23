package board

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// testBrowser returns the headless browser command for a browser test. Without
// BOARD_TEST_CHROME the test skips, or fails when BOARD_TEST_BROWSER_REQUIRED=1
// as in the board-browser CI job. Every browser test gets its browser here.
func testBrowser(t *testing.T) string {
	t.Helper()
	chrome := os.Getenv("BOARD_TEST_CHROME")
	if chrome != "" {
		return chrome
	}
	const hint = "set BOARD_TEST_CHROME to a headless browser command that dumps the DOM"
	if os.Getenv("BOARD_TEST_BROWSER_REQUIRED") == "1" {
		t.Fatal(hint)
	}
	t.Skip(hint)
	return ""
}

// A browser test that skips on its own, or that the board-browser job does not
// select, would pass CI without ever running.
func TestBrowserTestsAreSelectedByCI(t *testing.T) {
	const variable = "BOARD_TEST_" + "CHROME"
	var users []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			if path == "browser_test.go" && fn != nil && fn.Name.Name == "testBrowser" {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.BasicLit:
					if value, err := strconv.Unquote(node.Value); err == nil && strings.Contains(value, variable) {
						t.Errorf("%s: only testBrowser may read %s", fset.Position(node.Pos()), variable)
					}
				case *ast.Ident:
					if node.Name != "testBrowser" {
						break
					}
					if fn == nil || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
						t.Errorf("%s: call testBrowser from the Test function itself, so CI can select it by name", fset.Position(node.Pos()))
					} else if !slices.Contains(users, fn.Name.Name) {
						users = append(users, fn.Name.Name)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Env map[string]string `yaml:"env"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	selected := strings.Fields(workflow.Jobs["board-browser"].Env["BOARD_BROWSER_TESTS"])
	slices.Sort(selected)
	slices.Sort(users)
	if len(users) == 0 || !slices.Equal(selected, users) {
		t.Fatalf("BOARD_BROWSER_TESTS in the board-browser job must list exactly the tests that call testBrowser\n job: %v\ncode: %v", selected, users)
	}
}
