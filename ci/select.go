package main

// Which tests a run needs, read from the test sources so that there is no list to forget.

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
)

type testSource struct {
	files map[string]*ast.File // _test.go file name -> syntax
}

func parseTests(dir string) (testSource, error) {
	src := testSource{map[string]*ast.File{}}
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return src, err
	}
	fset := token.NewFileSet()
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, nil, parser.ParseComments)
		if err != nil {
			return src, err
		}
		src.files[filepath.Base(p)] = f
	}
	return src, nil
}

func isTestName(n string) bool {
	return (strings.HasPrefix(n, "Test") || strings.HasPrefix(n, "Fuzz") || strings.HasPrefix(n, "Example")) && n != "TestMain"
}

// needsTag says whether f is built only with the tag.
func needsTag(f *ast.File, tag string) bool {
	for _, g := range f.Comments {
		if g.Pos() >= f.Package {
			break
		}
		for _, c := range g.List {
			if x, err := constraint.Parse(c.Text); err == nil {
				return !x.Eval(func(t string) bool { return t != tag })
			}
		}
	}
	return false
}

// taggedTests are the tests that exist only with -tags tadenet.
func taggedTests(dir string) (map[string]bool, error) {
	src, err := parseTests(dir)
	res := map[string]bool{}
	for _, f := range src.files {
		if !needsTag(f, "tadenet") {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && isTestName(fn.Name.Name) {
				res[fn.Name.Name] = true
			}
		}
	}
	return res, err
}

// serialTests maps each test marked `//ci:serial <reason>` to its reason.
func serialTests(dir string) (map[string]string, error) {
	src, err := parseTests(dir)
	res := map[string]string{}
	for _, f := range src.files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Doc == nil {
				continue
			}
			for _, c := range fn.Doc.List {
				if reason, ok := strings.CutPrefix(c.Text, "//ci:serial "); ok {
					res[fn.Name.Name] = strings.TrimSpace(reason)
				}
			}
		}
	}
	return res, err
}

// testsMentioning returns the tests that have, themselves or in a function of the test files that
// they refer to, a string literal that match accepts. It errs towards too many.
func testsMentioning(dir string, match func(string) bool) (map[string]bool, error) {
	src, err := parseTests(dir)
	if err != nil {
		return nil, err
	}
	hit := map[string]bool{}
	refs := map[string]map[string]bool{}
	for _, f := range src.files {
		if needsTag(f, "tadenet") {
			continue
		}
		for _, d := range f.Decls {
			var names []string
			switch d := d.(type) { // variables and constants count for whoever refers to them
			case *ast.FuncDecl:
				names = []string{d.Name.Name}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						for _, n := range v.Names {
							names = append(names, n.Name)
						}
					}
				}
			}
			for _, name := range names {
				if refs[name] == nil {
					refs[name] = map[string]bool{}
				}
				ast.Inspect(d, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.Ident:
						refs[name][n.Name] = true
					case *ast.BasicLit:
						if s, err := strconv.Unquote(n.Value); err == nil && n.Kind == token.STRING && match(s) {
							hit[name] = true
						}
					}
					return true
				})
			}
		}
	}
	for again := true; again; {
		again = false
		for name, rs := range refs {
			for r := range rs {
				if !hit[name] && hit[r] {
					hit[name], again = true, true
				}
			}
		}
	}
	res := map[string]bool{}
	for name := range hit {
		if isTestName(name) {
			res[name] = true
		}
	}
	return res, nil
}

// A test reads documents when it names one, or lists the tracked files (the personal data check).
func mentionsDocs(s string) bool {
	return strings.HasSuffix(s, ".md") || s == "LICENSE" || s == "ls-files" || strings.HasPrefix(s, "docs/")
}

func mentionsMac(s string) bool { return s == "mac" || strings.HasPrefix(s, "mac/") }

func docsTests(dir string) (map[string]bool, error) { return testsMentioning(dir, mentionsDocs) }

// macTests includes docsTests: a change under mac/ may come with documents.
func macTests(dir string) (map[string]bool, error) {
	return testsMentioning(dir, func(s string) bool { return mentionsDocs(s) || mentionsMac(s) })
}
