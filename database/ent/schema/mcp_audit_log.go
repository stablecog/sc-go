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

// McpAuditLog records every tool call made over the admin MCP server.
type McpAuditLog struct {
	ent.Schema
}

func (McpAuditLog) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.UUID("user_id", uuid.UUID{}),
		field.UUID("grant_id", uuid.UUID{}),
		field.Text("client_name"),
		field.Text("tool"),
		field.Text("arguments"),
		field.Int("status"),
		field.Int("duration_ms"),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (McpAuditLog) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("mcp_audit_logs").
			Field("user_id").
			Required().
			Unique(),
	}
}

func (McpAuditLog) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("created_at"),
		index.Fields("user_id", "created_at"),
	}
}

func (McpAuditLog) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "mcp_audit_logs"},
	}
}
