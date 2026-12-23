package board

import (
	"fmt"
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
		for _, violation := range browserEnvViolations(path, fset, file) {
			t.Error(violation)
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			if path == "browser_test.go" && fn != nil && fn.Name.Name == "testBrowser" {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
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

// browserEnvViolations preserves the literal guard for all Go files and checks
// environment APIs in test files using the import names in the parsed file.
func browserEnvViolations(path string, fset *token.FileSet, file *ast.File) []string {
	const chrome = "BOARD_TEST_" + "CHROME"
	const required = "BOARD_TEST_BROWSER_REQUIRED"
	var violations []string
	report := func(node ast.Node, message string) {
		violations = append(violations, fmt.Sprintf("%s: %s", fset.Position(node.Pos()), message))
	}

	envPackages := make(map[string]string)
	if strings.HasSuffix(path, "_test.go") {
		for _, spec := range file.Imports {
			pkg, _ := strconv.Unquote(spec.Path.Value)
			if pkg != "os" && pkg != "syscall" {
				continue
			}
			name := pkg
			if spec.Name != nil {
				name = spec.Name.Name
			}
			switch name {
			case ".":
				report(spec, "dot import of "+pkg+" is not allowed in board tests")
			case "_":
				continue
			default:
				envPackages[name] = pkg
			}
		}
	}

	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		if path == "browser_test.go" && fn != nil && fn.Recv == nil && fn.Name.Name == "testBrowser" {
			continue
		}
		ast.PreorderStack(decl, nil, func(node ast.Node, ancestors []ast.Node) bool {
			switch node := node.(type) {
			case *ast.BasicLit:
				if value, err := strconv.Unquote(node.Value); err == nil && strings.Contains(value, chrome) {
					report(node, "only testBrowser may read "+chrome)
				}
			case *ast.SelectorExpr:
				pkg, ok := node.X.(*ast.Ident)
				if !ok || pkg.Obj != nil || envPackages[pkg.Name] == "" {
					break
				}
				api := envPackages[pkg.Name] + "." + node.Sel.Name
				switch node.Sel.Name {
				case "Environ", "ExpandEnv":
					report(node, api+" is only allowed inside testBrowser")
				case "Getenv", "LookupEnv":
					// Skip parentheses around the callee, but require a plain
					// string literal as its sole argument.
					parent := len(ancestors) - 1
					for parent >= 0 {
						if _, ok := ancestors[parent].(*ast.ParenExpr); !ok {
							break
						}
						parent--
					}
					if parent >= 0 {
						if call, ok := ancestors[parent].(*ast.CallExpr); ok && ast.Unparen(call.Fun) == node && len(call.Args) == 1 {
							if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
								if name, err := strconv.Unquote(literal.Value); err == nil && name != chrome && name != required {
									break
								}
							}
						}
					}
					report(node, api+" outside testBrowser requires a direct call with one non-browser string literal")
				}
			}
			return true
		})
	}
	return violations
}

func TestBrowserEnvGuard(t *testing.T) {
	const chrome = "BOARD_TEST_" + "CHROME"
	tests := []struct {
		name   string
		path   string
		source string
		want   string
	}{
		{"variable", "sample_test.go", `import "os"; func probe() { name := "BOARD_TEST_" + "CHROME"; _ = os.Getenv(name) }`, "os.Getenv"},
		{"inline", "sample_test.go", `import "os"; func probe() { _ = os.Getenv("BOARD_TEST_" + "CHROME") }`, "os.Getenv"},
		{"renamed import", "sample_test.go", `import host "os"; func probe() { _ = host.Getenv("BOARD_TEST_" + "CHROME") }`, "os.Getenv"},
		{"dot import", "sample_test.go", `import . "os"; func probe() { _ = Getenv("SOME_OTHER_NAME") }`, "dot import of os"},
		{"syscall", "sample_test.go", `import "syscall"; func probe() { _, _ = syscall.Getenv("BOARD_TEST_BROWSER_REQUIRED") }`, "syscall.Getenv"},
		{"function value", "sample_test.go", `import "os"; func probe() { f := os.Getenv; _ = f }`, "os.Getenv"},
		{"environ", "sample_test.go", `import "os"; func probe() { _ = os.Environ() }`, "os.Environ"},
		{"expand env", "sample_test.go", `import "os"; func probe() { _ = os.ExpandEnv("literal") }`, "os.ExpandEnv"},
		{"lookup env", "sample_test.go", `import "os"; func probe() { _, _ = os.LookupEnv("BOARD_TEST_BROWSER_REQUIRED") }`, "os.LookupEnv"},
		{"other literal", "sample_test.go", `import "os"; func probe() { _ = os.Getenv("SOME_OTHER_NAME") }`, ""},
		{"shadowed import", "sample_test.go", `import "os"; var _ = os.Args; func probe(os interface{ Environ() }) { os.Environ() }`, ""},
		{"browser helper", "browser_test.go", `import "os"; func testBrowser() { _ = os.Getenv("` + chrome + `") }`, ""},
		{"same name in another file", "sample_test.go", `import "os"; func testBrowser() { _ = os.Environ() }`, "os.Environ"},
		{"existing literal guard", "sample.go", `const hint = "set ` + chrome + ` to run"`, "only testBrowser may read " + chrome},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, tt.path, "package board\n"+tt.source, 0)
			if err != nil {
				t.Fatal(err)
			}
			violations := browserEnvViolations(tt.path, fset, file)
			if tt.want == "" {
				if len(violations) != 0 {
					t.Fatalf("unexpected violations: %v", violations)
				}
			} else if len(violations) != 1 || !strings.Contains(violations[0], tt.want) {
				t.Fatalf("expected one violation containing %q, got %v", tt.want, violations)
			}
		})
	}
}
