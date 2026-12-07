package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// OAuthGrant is a connected app: one user's consent to one MCP client. Its
// tokens rotate underneath it, and revoking it ends them all.
type OAuthGrant struct {
	ent.Schema
}

func (OAuthGrant) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.UUID("user_id", uuid.UUID{}),
		field.Text("client_id"),
		field.Text("client_name"),
		field.Enum("client_kind").Values("dynamic", "metadata_document"),
		field.Text("client_uri").Default(""),
		field.Text("redirect_uri"),
		field.Enum("access").Values("read", "write"),
		field.Text("resource"),
		field.Text("scope").Default(""),
		field.Time("last_used_at").Optional().Nillable(),
		field.Time("revoked_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (OAuthGrant) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("oauth_grants").
			Field("user_id").
			Required().
			Unique(),
		edge.To("tokens", OAuthGrantToken.Type).
			Annotations(entsql.Annotation{
				OnDelete: entsql.Cascade,
			}),
	}
}

func (OAuthGrant) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("user_id"),
		index.Fields("client_id"),
	}
}

func (OAuthGrant) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "oauth_grants"},
	}
}
