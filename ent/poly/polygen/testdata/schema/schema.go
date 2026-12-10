// Package schema is a fixture: a TPC pattern with two members, pointed at by a forward edge and an inverse one.
package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/mixin"
	"github.com/acdifran/go-tools/ent/poly"
)

type User struct{ ent.Schema }

func (User) Patterns() []poly.Pattern { return []poly.Pattern{ActorPattern{}} }

func (User) Edges() []ent.Edge { return []ent.Edge{edge.To("notes", Note.Type)} }

type Agent struct{ ent.Schema }

func (Agent) Patterns() []poly.Pattern { return []poly.Pattern{ActorPattern{}} }

func (Agent) Edges() []ent.Edge { return []ent.Edge{edge.To("notes", Note.Type)} }

type Asset struct{ ent.Schema }

func (Asset) Edges() []ent.Edge {
	return []ent.Edge{poly.To("actor", ActorPattern{}).Optional().Immutable().Implements("WithActor")}
}

type Note struct{ ent.Schema }

func (Note) Edges() []ent.Edge { return []ent.Edge{poly.To("author", ActorPattern{}).Ref("notes")} }

type OwnedMixin struct{ mixin.Schema }

func (OwnedMixin) Edges() []ent.Edge {
	return []ent.Edge{poly.To("owner", ActorPattern{}).Implements("WithOwner")}
}

// File points at the same pattern twice, once from a mixin.
type File struct{ ent.Schema }

func (File) Mixin() []ent.Mixin { return []ent.Mixin{OwnedMixin{}} }

func (File) Edges() []ent.Edge {
	return []ent.Edge{
		poly.To("created_by", ActorPattern{}).
			ColumnPrefix("created_by").
			Optional().
			Immutable().
			Implements("WithCreatedBy"),
	}
}

type Ticket struct{ ent.Schema }

func (Ticket) Edges() []ent.Edge { return []ent.Edge{poly.To("assignee", ActorPattern{}).Optional()} }
