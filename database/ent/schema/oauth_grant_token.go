package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"github.com/google/uuid"
)

// OAuthGrantToken is an access or refresh token of a grant, stored as a hash.
// used_at marks a refresh token retired by rotation.
type OAuthGrantToken struct {
	ent.Schema
}

func (OAuthGrantToken) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.UUID("grant_id", uuid.UUID{}),
		field.Enum("kind").Values("access", "refresh"),
		field.Text("token_hash").Unique().Sensitive(),
		field.Time("expires_at"),
		field.Time("used_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (OAuthGrantToken) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("grant", OAuthGrant.Type).
			Ref("tokens").
			Field("grant_id").
			Required().
			Unique(),
	}
}

func (OAuthGrantToken) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "oauth_grant_tokens"},
	}
}
