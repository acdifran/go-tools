package polygen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/template"

	"entgo.io/contrib/entgql"

	"entgo.io/ent/entc/gen"
	"entgo.io/ent/schema/field"
	"github.com/acdifran/go-tools/ent/poly"
	"github.com/samber/lo"
	"golang.org/x/tools/imports"
)

type tpcPattern struct {
	Name    string
	IDType  string
	Members []*tpcMember
	Shared  []*gen.Field
	Methods []method
	// Set by entgql.Implements with the pattern's own name, which every member gets from the pattern.
	GraphQL bool
}

func (p *tpcPattern) Package() string { return strings.ToLower(p.Name) }

type tpcMember struct {
	T         *gen.Type
	Prefix    string
	Overrides map[string]bool
}

type method struct {
	Name, Params, Args, Results string
}

type pointerEdge struct {
	PolyEdge
	P       *tpcPattern
	Members []pointerMember
	GraphQL bool
}

type pointerMember struct {
	T     *gen.Type
	Field *gen.Field
	Edge  *gen.Edge
}

type pointer struct {
	T     *gen.Type
	Edges []*pointerEdge
}

func (p *pointer) Imports() []string {
	var out []string
	for _, e := range p.Edges {
		if pkg := e.P.Package(); !slices.Contains(out, pkg) {
			out = append(out, pkg)
		}
	}
	return out
}

type edgeInterface struct {
	Name string
	P    *tpcPattern
}

type model struct {
	Package    string
	Schema     string
	GraphQL    bool
	Patterns   []*tpcPattern
	Pointers   []*pointer
	Interfaces []edgeInterface
}

func buildModel(g *gen.Graph) (*model, error) {
	m := &model{
		Package:    g.Package,
		Schema:     g.Schema,
		GraphQL:    false,
		Patterns:   nil,
		Pointers:   nil,
		Interfaces: nil,
	}
	if _, err := os.Stat(filepath.Join(g.Target, "gql_collection.go")); err == nil {
		m.GraphQL = true
	}
	src, err := handWritten(g.Target)
	if err != nil {
		return nil, err
	}
	byName := map[string]*tpcPattern{}
	for _, n := range g.Nodes {
		ma, ok := decode[poly.MemberAnnotation](n.Annotations[poly.MemberAnnotationName])
		if !ok {
			continue
		}
		p := byName[ma.Pattern]
		if p == nil {
			p = &tpcPattern{
				Name:    ma.Pattern,
				IDType:  n.ID.Type.String(),
				Members: nil,
				Shared:  nil,
				Methods: nil,
				GraphQL: false,
			}
			byName[ma.Pattern] = p
			m.Patterns = append(m.Patterns, p)
			for _, f := range n.Fields {
				for _, name := range ma.Fields {
					if f.Name == name {
						p.Shared = append(p.Shared, f)
					}
				}
			}
			p.Methods = src.methods[ma.Pattern+"Methods"]
		}
		if n.ID.Type.String() != p.IDType {
			return nil, fmt.Errorf(
				"pattern %s: members' ids differ (%s and %s)",
				p.Name,
				p.IDType,
				n.ID.Type,
			)
		}
		prefix, _ := decode[struct{ Prefix string }](n.Annotations["PULID"])
		p.Members = append(
			p.Members,
			&tpcMember{T: n, Prefix: prefix.Prefix, Overrides: src.methodsOf[n.Name]},
		)
	}
	sort.Slice(m.Patterns, func(i, j int) bool { return m.Patterns[i].Name < m.Patterns[j].Name })
	for _, p := range m.Patterns {
		if err := checkPattern(g, p); err != nil {
			return nil, err
		}
	}
	interfaces := map[string]*tpcPattern{}
	for _, n := range g.Nodes {
		pes, ok := decode[[]PolyEdge](n.Annotations[poly.EdgesAnnotationName])
		if !ok {
			continue
		}
		ptr := &pointer{T: n, Edges: nil}
		for _, pe := range pes {
			e := &pointerEdge{PolyEdge: pe, P: byName[pe.Pattern], Members: nil, GraphQL: false}
			e.GraphQL = m.GraphQL && gqlType(n) && e.P.GraphQL
			for _, pm := range pe.Members {
				var mem pointerMember
				for _, f := range n.Fields {
					if f.Name == pm.Field {
						mem.Field = f
					}
				}
				for _, ed := range n.Edges {
					if ed.Name == pm.Edge {
						mem.Edge, mem.T = ed, ed.Type
					}
				}
				e.Members = append(e.Members, mem)
			}
			ptr.Edges = append(ptr.Edges, e)
			interfaces[pe.Name] = e.P
		}
		m.Pointers = append(m.Pointers, ptr)
	}
	for name, p := range interfaces {
		m.Interfaces = append(m.Interfaces, edgeInterface{Name: name, P: p})
	}
	sort.Slice(
		m.Interfaces,
		func(i, j int) bool { return m.Interfaces[i].Name < m.Interfaces[j].Name },
	)
	return m, nil
}

func gqlType(t *gen.Type) bool {
	a, _ := decode[entgql.Annotation](t.Annotations[entgql.Annotation{}.Name()])
	return !a.Skip.Is(entgql.SkipType)
}

func checkPattern(g *gen.Graph, p *tpcPattern) error {
	for _, n := range g.Nodes {
		if n.PackageDir() == p.Package() {
			return fmt.Errorf("pattern %s: its predicate package %q is %s's package", p.Name, p.Package(), n.Name)
		}
	}
	for _, mem := range p.Members {
		a, _ := decode[entgql.Annotation](mem.T.Annotations[entgql.Annotation{}.Name()])
		if slices.Contains(a.Implements, p.Name) {
			p.GraphQL = true
		}
	}
	if !p.GraphQL {
		return nil
	}
	for _, mem := range p.Members {
		if !gqlType(mem.T) {
			return fmt.Errorf(
				"pattern %s is a GraphQL interface (entgql.Implements(%q)), but its member %s isn't a GraphQL type",
				p.Name,
				p.Name,
				mem.T.Name,
			)
		}
	}
	return nil
}

type source struct {
	methods   map[string][]method        // methods declared on a <Pattern>Methods type
	methodsOf map[string]map[string]bool // methods members declare themselves, which override the pattern's
}

// Only hand-written files count: the forwarders this package generated last time would otherwise look like
// overrides and suppress themselves.
func handWritten(dir string) (*source, error) {
	out := &source{methods: map[string][]method{}, methodsOf: map[string]map[string]bool{}}
	fset := token.NewFileSet()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fset, path, b, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if ast.IsGenerated(f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			id, ok := recv.(*ast.Ident)
			if !ok {
				continue
			}
			if strings.HasSuffix(id.Name, "Methods") {
				mt := method{
					Name: fn.Name.Name,
					Params: string(
						b[fset.Position(fn.Type.Params.Opening).Offset : fset.Position(fn.Type.Params.Closing).Offset+1],
					),
					Args:    "",
					Results: "",
				}
				var args []string
				for _, p := range fn.Type.Params.List {
					for _, n := range p.Names {
						args = append(args, n.Name)
					}
				}
				mt.Args = strings.Join(args, ", ")
				if fn.Type.Results != nil {
					mt.Results = string(
						b[fset.Position(fn.Type.Results.Pos()).Offset:fset.Position(fn.Type.Results.End()).Offset],
					)
				}
				out.methods[id.Name] = append(out.methods[id.Name], mt)
				continue
			}
			if out.methodsOf[id.Name] == nil {
				out.methodsOf[id.Name] = map[string]bool{}
			}
			out.methodsOf[id.Name][fn.Name.Name] = true
		}
	}
	return out, nil
}

var funcs = template.FuncMap{
	"pascal": gen.Funcs["pascal"],
	"base":   path.Base,
	"lower":  strings.ToLower,
	"goType": func(f *gen.Field) string {
		if f.Nillable {
			return "*" + f.Type.String()
		}
		return f.Type.String()
	},
	"isString":       func(f *gen.Field) bool { return f.Type.Type == field.TypeString },
	"updateBuilders": func(node string) []string { return []string{node + "Update", node + "UpdateOne"} },
}

// writeOutput writes the poly API into the generated package. Files it owns start with poly_, so a removed
// pattern or edge leaves nothing stale behind.
func writeOutput(g *gen.Graph) error {
	m, err := buildModel(g)
	if err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(g.Target, "runtime", runtimeFile))
	dirs := []string{g.Target}
	for _, n := range g.Nodes {
		dirs = append(dirs, filepath.Join(g.Target, n.PackageDir()))
	}
	for _, d := range dirs {
		stale, _ := filepath.Glob(filepath.Join(d, "poly_*.go"))
		for _, f := range stale {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	if err := removeTPHOutput(g.Target); err != nil {
		return err
	}
	stalePatterns, _ := filepath.Glob(filepath.Join(g.Target, "*", patternFile))
	for _, f := range stalePatterns {
		if err := os.Remove(f); err != nil {
			return err
		}
		if rest, _ := os.ReadDir(filepath.Dir(f)); len(rest) == 0 {
			_ = os.Remove(filepath.Dir(f))
		}
	}
	write := func(path, tmpl string, data any) error {
		t, err := template.New(path).Funcs(funcs).Parse(tmpl)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, data); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		full := filepath.Join(g.Target, path)
		src, err := imports.Process(full, buf.Bytes(), nil)
		if err != nil {
			return fmt.Errorf("formatting %s: %w\n%s", path, err, buf.String())
		}
		return os.WriteFile(full, src, 0o644)
	}
	if err := write("poly_patterns.go", patternsTmpl, m); err != nil {
		return err
	}
	for _, p := range m.Patterns {
		if err := os.MkdirAll(filepath.Join(g.Target, p.Package()), 0o755); err != nil {
			return err
		}
		first := p.Members[0].T
		imports := []string{path.Join(g.Package, first.PackageDir()), first.ID.Type.PkgPath}
		for _, f := range p.Shared {
			imports = append(imports, f.Type.PkgPath)
		}
		data := map[string]any{"P": p, "First": first, "Imports": lo.Compact(lo.Uniq(imports))}
		if err := write(filepath.Join(p.Package(), patternFile), patternPkgTmpl, data); err != nil {
			return err
		}
	}
	for _, ptr := range m.Pointers {
		data := map[string]any{"M": m, "T": ptr}
		if err := write(
			filepath.Join(ptr.T.PackageDir(), "poly_where.go"),
			whereTmpl,
			data,
		); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(g.Target, "runtime")); err == nil {
		if err := write(filepath.Join("runtime", runtimeFile), runtimeTmpl, m); err != nil {
			return err
		}
	}
	return writeTPH(g)
}

const header = "// Code generated by polygen. DO NOT EDIT.\n\n"

const patternFile = "poly_pattern.go"

var patternPkgTmpl = header + `package {{ .P.Package }}

import (
	"entgo.io/ent/dialect/sql"
	{{- range .Imports }}
	"{{ . }}"
	{{- end }}
)
{{ $fp := .First.Package }}
// Predicate filters a row of any member. A shared field has the same column in every member's table, so each
// predicate is the first member's ent predicate, which applies to any of them.
type Predicate func(*sql.Selector)

func ID(id {{ .P.IDType }}) Predicate { return Predicate({{ $fp }}.ID(id)) }
{{- range $op := .First.ID.Ops }}
{{- $arg := "id" }}{{ if $op.Variadic }}{{ $arg = "ids" }}{{ end }}

func ID{{ $op.Name }}({{ if not $op.Niladic }}{{ $arg }} {{ if $op.Variadic }}...{{ end }}{{ $.P.IDType }}{{ end }}) Predicate {
	return Predicate({{ $fp }}.ID{{ $op.Name }}({{ if not $op.Niladic }}{{ $arg }}{{ if $op.Variadic }}...{{ end }}{{ end }}))
}
{{- end }}
{{- range $f := .P.Shared }}
{{- range $op := $f.Ops }}
{{- $arg := "v" }}{{ if $op.Variadic }}{{ $arg = "vs" }}{{ end }}

func {{ $f.StructField }}{{ $op.Name }}({{ if not $op.Niladic }}{{ $arg }} {{ if $op.Variadic }}...{{ end }}{{ $f.Type.String }}{{ end }}) Predicate {
	return Predicate({{ $fp }}.{{ $f.StructField }}{{ $op.Name }}({{ if not $op.Niladic }}{{ $arg }}{{ if $op.Variadic }}...{{ end }}{{ end }}))
}
{{- end }}
{{- end }}

func And(ps ...Predicate) Predicate { return Predicate(sql.AndPredicates(ps...)) }

func Or(ps ...Predicate) Predicate { return Predicate(sql.OrPredicates(ps...)) }

func Not(p Predicate) Predicate { return Predicate(sql.NotPredicates(p)) }
`

const runtimeFile = "runtime_poly.go"

var patternsTmpl = header + `package {{ base .Package }}

import (
	"context"
	"strings"

	"entgo.io/ent"
	"entgo.io/ent/entql"
	"github.com/99designs/gqlgen/graphql"
	"github.com/acdifran/go-tools/pulid"
)

var polyEdgeHooks = map[string][]ent.Hook{}

// PolyRegisterHooks is called from the generated runtime package, which can import the schema.
func PolyRegisterHooks(node string, hooks []ent.Hook) { polyEdgeHooks[node] = hooks }

func polyInitConfig(cfg *config) {
	{{- range .Pointers }}
	cfg.hooks.{{ .T.Name }} = append(cfg.hooks.{{ .T.Name }}, polyEdgeHooks["{{ .T.Name }}"]...)
	{{- end }}
}

{{- range $p := .Patterns }}

type {{ $p.Name }} interface {
	{{- if and $.GraphQL $p.GraphQL }}
	Noder
	{{- end }}
	is{{ $p.Name }}()
	GetID() {{ $p.IDType }}
	{{- range $p.Shared }}
	Get{{ pascal .Name }}() {{ goType . }}
	{{- end }}
	{{- range $p.Methods }}
	{{ .Name }}{{ .Params }} {{ .Results }}
	{{- end }}
}

type {{ lower $p.Name }}Fields interface {
	GetID() {{ $p.IDType }}
	{{- range $p.Shared }}
	Get{{ pascal .Name }}() {{ goType . }}
	{{- end }}
}

// {{ $p.Name }}Methods holds methods written once for every {{ $p.Name }}; it sees only the shared fields.
type {{ $p.Name }}Methods struct{ {{ lower $p.Name }}Fields }

{{- range $mem := $p.Members }}{{ $n := $mem.T.Name }}

var _ {{ $p.Name }} = (*{{ $n }})(nil)

func (*{{ $n }}) is{{ $p.Name }}() {}
{{- range $p.Methods }}{{ if not (index $mem.Overrides .Name) }}

func (n *{{ $n }}) {{ .Name }}{{ .Params }} {{ .Results }} {
	return {{ $p.Name }}Methods{n}.{{ .Name }}({{ .Args }})
}
{{- end }}{{ end }}
{{- end }}
{{- end }}

{{- range .Interfaces }}{{ $E := pascal .Name }}{{ $p := .P }}

type With{{ $E }} interface {
	{{ $E }}(ctx context.Context) ({{ $p.Name }}, error)
	{{ $E }}OrErr() ({{ $p.Name }}, error)
	{{ $E }}ID() *{{ $p.IDType }}
}
{{- end }}

{{- range $ptr := .Pointers }}{{ $n := $ptr.T.Name }}
{{- range $e := $ptr.Edges }}{{ $E := pascal $e.Name }}{{ $p := $e.P }}

func (n *{{ $n }}) {{ $E }}(ctx context.Context) ({{ $p.Name }}, error) {
	switch {
	{{- range $e.Members }}
	case n.{{ .Field.StructField }} != nil:
		if v, err := n.Edges.{{ .Edge.StructField }}OrErr(); err == nil {
			return v, nil
		}
		v, err := n.Query{{ .Edge.StructField }}().Only(ctx)
		if err != nil || v == nil {
			return nil, MaskNotFound(err)
		}
		return v, nil
	{{- end }}
	}
	return nil, nil
}

func (n *{{ $n }}) {{ $E }}OrErr() ({{ $p.Name }}, error) {
	switch {
	{{- range $e.Members }}
	case n.{{ .Field.StructField }} != nil:
		v, err := n.Edges.{{ .Edge.StructField }}OrErr()
		if err != nil {
			return nil, err
		}
		return v, nil
	{{- end }}
	}
	return nil, &NotFoundError{label: "{{ $e.Name }}"}
}

func (n *{{ $n }}) {{ $E }}ID() *{{ $p.IDType }} {
	{{- range $e.Members }}
	if n.{{ .Field.StructField }} != nil {
		return n.{{ .Field.StructField }}
	}
	{{- end }}
	return nil
}
{{- range $e.Members }}

func (n *{{ $n }}) {{ if $e.Prefixed }}{{ $E }}{{ end }}From{{ .T.Name }}() bool { return n.{{ .Field.StructField }} != nil }
{{- end }}

func (m *{{ $n }}Mutation) {{ $E }}ID() (r {{ $p.IDType }}, exists bool) {
	{{- range $e.Members }}
	if id, ok := m.{{ .Field.StructField }}(); ok {
		return id, true
	}
	{{- end }}
	return
}

{{- $mutable := not (index $e.Members 0).Field.Immutable }}

// Set{{ $E }}ID picks the member from the id's prefix.
{{- if $mutable }} Setting one clears the others, since only one can be set.{{ end }}
func (m *{{ $n }}Mutation) Set{{ $E }}ID(id {{ $p.IDType }}) {
	switch {
	{{- range $mem := $p.Members }}{{ range $e.Members }}{{ if eq .T.Name $mem.T.Name }}
	case strings.HasPrefix(string(id), "{{ $mem.Prefix }}"):
		{{- if $mutable }}
		m.clear{{ $E }}Except("{{ .Field.Name }}")
		m.{{ .Field.MutationReset }}()
		{{- end }}
		m.{{ .Field.MutationSet }}(id)
	{{- end }}{{ end }}{{ end }}
	}
}
{{- if $mutable }}

func (m *{{ $n }}Mutation) clear{{ $E }}Except(field string) {
	{{- range $e.Members }}
	if field != "{{ .Field.Name }}" {
		m.{{ .Field.MutationReset }}()
		if !m.Op().Is(OpCreate) {
			m.{{ .Field.MutationClear }}()
		}
	}
	{{- end }}
}
{{- range $b := updateBuilders $n }}

func (u *{{ $b }}) Set{{ $E }}ID(id {{ $p.IDType }}) *{{ $b }} {
	u.mutation.Set{{ $E }}ID(id)
	return u
}
{{- if $e.Optional }}

func (u *{{ $b }}) Clear{{ $E }}() *{{ $b }} {
	u.mutation.clear{{ $E }}Except("")
	return u
}
{{- end }}
{{- end }}
{{- end }}

func (c *{{ $n }}Create) Set{{ $E }}ID(id {{ $p.IDType }}) *{{ $n }}Create {
	c.mutation.Set{{ $E }}ID(id)
	return c
}

func (q *{{ $n }}Query) With{{ $E }}() *{{ $n }}Query {
	return q{{ range $e.Members }}.With{{ .Edge.StructField }}(){{ end }}
}

func (f *{{ $n }}Filter) Where{{ $E }}IDEQ(id {{ $p.IDType }}) {
	f.Where(entql.Or(
	{{- range $e.Members }}
		entql.{{ if isString .Field }}StringEQ(string(id)){{ else }}IntEQ(int(id)){{ end }}.Field("{{ .Field.Name }}"),
	{{- end }}
	))
}
{{- if $e.GraphQL }}

func (q *{{ $n }}Query) {{ $E }}CollectFields(
	ctx context.Context,
	field graphql.CollectedField,
	path *[]string,
	fieldSeen map[string]struct{},
	selectedFields *[]string,
	oneNode bool,
	opCtx *graphql.OperationContext,
	satisfies ...string,
) error {
	{{- range $e.Members }}
	{
		mq := (&{{ .T.Name }}Client{config: q.config}).Query()
		p := append(append([]string(nil), *path...), field.Alias)
		if err := mq.collectField(ctx, oneNode, opCtx, field, p, mayAddCondition(satisfies, {{ lower .T.Name }}Implementors)...); err != nil {
			return err
		}
		q.With{{ .Edge.StructField }}(func(x *{{ .T.Name }}Query) { *x = *mq })
		if _, ok := fieldSeen["{{ .Field.Name }}"]; !ok {
			*selectedFields = append(*selectedFields, "{{ .Field.Name }}")
			fieldSeen["{{ .Field.Name }}"] = struct{}{}
		}
	}
	{{- end }}
	return nil
}
{{- end }}
{{- end }}
{{- end }}
`

var whereTmpl = header + `package {{ .T.T.Package }}

import (
	"{{ .M.Package }}/predicate"
	{{- range .T.Imports }}
	"{{ $.M.Package }}/{{ . }}"
	{{- end }}
)
{{ $n := .T.T.Name }}
{{- range $e := .T.Edges }}{{ $E := pascal $e.Name }}

func {{ $E }}ID(id {{ $e.P.IDType }}) predicate.{{ $n }} {
	return Or({{ range $i, $m := $e.Members }}{{ if $i }}, {{ end }}{{ .Field.StructField }}(id){{ end }})
}

// NULL <> id is NULL, so a member column that isn't set has to count as not equal.
func {{ $E }}IDNEQ(id {{ $e.P.IDType }}) predicate.{{ $n }} {
	return And({{ range $i, $m := $e.Members }}{{ if $i }}, {{ end }}Or({{ .Field.StructField }}IsNil(), {{ .Field.StructField }}NEQ(id)){{ end }})
}

func Has{{ $E }}() predicate.{{ $n }} {
	return Or({{ range $i, $m := $e.Members }}{{ if $i }}, {{ end }}Has{{ .Edge.StructField }}(){{ end }})
}

func Has{{ $E }}With(preds ...{{ $e.P.Package }}.Predicate) predicate.{{ $n }} {
	{{- range $e.Members }}
	{{ lower .T.Name }}Preds := make([]predicate.{{ .T.Name }}, len(preds))
	{{- end }}
	for i, p := range preds {
		{{- range $e.Members }}
		{{ lower .T.Name }}Preds[i] = predicate.{{ .T.Name }}(p)
		{{- end }}
	}
	return Or({{ range $i, $m := $e.Members }}{{ if $i }}, {{ end }}Has{{ .Edge.StructField }}With({{ lower .T.Name }}Preds...){{ end }})
}

var {{ $E }}Fields = []string{ {{- range $i, $m := $e.Members }}{{ if $i }}, {{ end }}Field{{ .Field.StructField }}{{ end -}} }
{{- end }}
`

var runtimeTmpl = header + `package runtime

import (
	"github.com/acdifran/go-tools/ent/poly"
	"{{ .Package }}"
	"{{ .Schema }}"
)

func init() {
	{{- range .Pointers }}{{ $n := .T.Name }}
	{{ base $.Package }}.PolyRegisterHooks("{{ $n }}", poly.SchemaEdgeHooks(schema.{{ $n }}{}))
	{{- end }}
}
`
