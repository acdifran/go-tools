package entc

import (
	"bytes"
	"embed"
	"fmt"
	"go/format"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"unicode"

	"entgo.io/ent"
	"entgo.io/ent/entc/gen"
	"github.com/acdifran/go-tools/ent/poly"
	"github.com/acdifran/go-tools/ent/schema"
)

type TemplateData struct {
	Node    *gen.Type
	Actions []*schema.ActionDef
	EntName string
}

func getActions(node *gen.Type, registry map[string]ent.Interface) ([]*schema.ActionDef, error) {
	entNode, ok := registry[node.Name]
	if !ok {
		return nil, fmt.Errorf("type %s not found in registry", node.Name)
	}

	actions := []*schema.ActionDef{}
	mixins := poly.Mixins(entNode)

	for _, mixin := range mixins {
		mixinWithActions, ok := mixin.(schema.EntWithActions)
		if ok {
			actionsFromMixin := mixinWithActions.Actions()
			actions = append(actions, actionsFromMixin...)
		}
	}

	entWithActions, ok := entNode.(schema.EntWithActions)
	if ok {
		actionsFromEnt := entWithActions.Actions()
		actions = append(actions, actionsFromEnt...)
	}

	return actions, nil
}

func BuildEntTemplates(
	entTemplates []*gen.Template,
	graph *gen.Graph,
	registry map[string]ent.Interface,
	entName string,
	basedir string,
) {
	for _, template := range entTemplates {
		for _, node := range graph.Nodes {
			actions, err := getActions(node, registry)
			if err != nil {
				log.Fatalf("getting actions for %s: %v", node.Name, err)
			}
			data := &TemplateData{Node: node, Actions: actions, EntName: entName}

			filename := filepath.Join(
				basedir,
				entName,
				strings.ToLower(node.Name)+"_"+template.Name()+".go",
			)
			var buf bytes.Buffer
			if err := template.ExecuteTemplate(&buf, template.Name(), data); err != nil {
				log.Fatalf("executing template for %s: %v", node.Name, err)
			}
			// Written formatted so the package compiled before the project's formatter runs
			// (e.g. by gqlgen loading it) is the one that gets committed, and stays cached.
			src, err := format.Source(buf.Bytes())
			if err != nil {
				log.Fatalf("formatting %s: %v", filename, err)
			}
			if err := os.WriteFile(filename, src, 0o644); err != nil {
				log.Fatalf("writing file %s: %v", filename, err)
			}
		}
	}
}

func LoadTemplates(
	funcMap template.FuncMap,
	paths ...string,
) ([]*gen.Template, error) {
	var templates []*gen.Template

	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			files, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}

			for _, file := range files {
				if filepath.Ext(file.Name()) == ".tmpl" {
					template, err := gen.NewTemplate(strings.TrimSuffix(file.Name(), ".go.tmpl")).
						Funcs(funcMap).
						ParseFiles(filepath.Join(path, file.Name()))
					if err != nil {
						return nil, fmt.Errorf("parsing template %s: %w", file.Name(), err)
					}
					templates = append(templates, template)
				}
			}
		}
	}

	return templates, nil
}

func LoadEmbededTemplates(
	funcMap template.FuncMap,
	embeddedFS embed.FS,
	paths ...string,
) ([]*gen.Template, error) {
	var templates []*gen.Template

	for _, path := range paths {
		files, err := fs.ReadDir(embeddedFS, path)
		if err != nil {
			return nil, fmt.Errorf("reading embedded templates %s: %w", path, err)
		}
		for _, file := range files {
			if filepath.Ext(file.Name()) != ".tmpl" {
				continue
			}
			data, err := fs.ReadFile(embeddedFS, path+"/"+file.Name())
			if err != nil {
				return nil, fmt.Errorf("reading embedded template %s: %w", file.Name(), err)
			}
			template, err := gen.NewTemplate(strings.TrimSuffix(file.Name(), ".go.tmpl")).
				Funcs(funcMap).
				Parse(string(data))
			if err != nil {
				return nil, fmt.Errorf("parsing embedded template %s: %w", file.Name(), err)
			}
			templates = append(templates, template)
		}
	}

	return templates, nil
}

func NodeImplementorsVar(n *gen.Type) string {
	return strings.ToLower(n.Name) + "Implementors"
}

func FirstWordPascalCase(s string) string {
	if s == "" {
		return ""
	}
	for i := 1; i < len(s); i++ {
		if unicode.IsUpper(rune(s[i])) && i > 0 && unicode.IsLower(rune(s[i-1])) {
			return s[:i]
		}
	}
	return s
}
