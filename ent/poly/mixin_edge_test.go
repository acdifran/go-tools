package poly_test

import (
	"testing"

	"entgo.io/ent"
	"entgo.io/ent/privacy"
	"entgo.io/ent/schema/mixin"
	"github.com/acdifran/go-tools/ent/poly"
	"github.com/acdifran/go-tools/ent/privacystage"
)

type ownerPattern struct{ poly.TPC }

type ownedMixin struct{ mixin.Schema }

func (ownedMixin) Edges() []ent.Edge {
	return []ent.Edge{
		poly.To("owner", ownerPattern{}).
			Hooks(func(next ent.Mutator) ent.Mutator { return next }).
			Privacy(privacystage.Policy{
				Deny: privacy.Policy{Mutation: privacy.MutationPolicy{privacy.AlwaysAllowRule()}},
			}),
	}
}

type ownedRow struct{ ent.Schema }

func (ownedRow) Mixin() []ent.Mixin { return []ent.Mixin{ownedMixin{}} }

// A mixin's edge expands like a schema's own, so dropping its hooks or rules would leave a row unguarded.
func TestMixinPolyEdgeKeepsItsHooksAndPrivacy(t *testing.T) {
	if got := len(poly.SchemaEdgeHooks(ownedRow{})); got != 1 {
		t.Errorf("%d hooks from the mixin's edge, want 1", got)
	}
	if got := len(poly.Privacy(ownedRow{})); got != 1 {
		t.Errorf("%d privacy contributors, want the mixin's edge", got)
	}
}
