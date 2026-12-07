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

// OAuthAuthorizationCode is a consent waiting to be exchanged. Only the hash
// of the code is stored, with a snapshot of the client and the chosen access.
type OAuthAuthorizationCode struct {
	ent.Schema
}

func (OAuthAuthorizationCode) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.Text("code_hash").Unique().Sensitive(),
		field.UUID("user_id", uuid.UUID{}),
		field.Text("client_id"),
		field.Text("client_name"),
		field.Enum("client_kind").Values("dynamic", "metadata_document"),
		field.Text("client_uri").Default(""),
		field.Text("redirect_uri"),
		field.Text("code_challenge"),
		field.Text("resource"),
		field.Text("scope").Default(""),
		field.Enum("access").Values("read", "write"),
		field.Time("expires_at"),
		field.Time("used_at").Optional().Nillable(),
		field.UUID("grant_id", uuid.UUID{}).Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (OAuthAuthorizationCode) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("oauth_authorization_codes").
			Field("user_id").
			Required().
			Unique(),
	}
}

func (OAuthAuthorizationCode) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "oauth_authorization_codes"},
	}
}
