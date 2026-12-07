-- Admin MCP server: OAuth clients, consents (grants) and their tokens, and an
-- audit log of tool calls. Matches database/ent/schema/{oauth_*,mcp_audit_log}.go.
--
-- Run as the role the API connects with (or a superuser): row level security
-- is enabled with no policies, so only the owner can read these tables and
-- they stay hidden from Supabase's REST API.

CREATE TABLE public.oauth_clients (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    client_id text NOT NULL,
    name text NOT NULL,
    redirect_uris jsonb NOT NULL,
    client_uri text DEFAULT ''::text NOT NULL,
    last_used_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    updated_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    CONSTRAINT oauth_clients_pkey PRIMARY KEY (id),
    CONSTRAINT oauth_clients_client_id_key UNIQUE (client_id)
);

CREATE TABLE public.oauth_authorization_codes (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    code_hash text NOT NULL,
    client_id text NOT NULL,
    client_name text NOT NULL,
    client_kind character varying NOT NULL CHECK (client_kind IN ('dynamic', 'metadata_document')),
    client_uri text DEFAULT ''::text NOT NULL,
    redirect_uri text NOT NULL,
    code_challenge text NOT NULL,
    resource text NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    access character varying NOT NULL CHECK (access IN ('read', 'write')),
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    grant_id uuid,
    created_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    user_id uuid NOT NULL,
    CONSTRAINT oauth_authorization_codes_pkey PRIMARY KEY (id),
    CONSTRAINT oauth_authorization_codes_code_hash_key UNIQUE (code_hash),
    CONSTRAINT oauth_authorization_codes_users_oauth_authorization_codes FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE TABLE public.oauth_grants (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    client_id text NOT NULL,
    client_name text NOT NULL,
    client_kind character varying NOT NULL CHECK (client_kind IN ('dynamic', 'metadata_document')),
    client_uri text DEFAULT ''::text NOT NULL,
    redirect_uri text NOT NULL,
    access character varying NOT NULL CHECK (access IN ('read', 'write')),
    resource text NOT NULL,
    scope text DEFAULT ''::text NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    updated_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    user_id uuid NOT NULL,
    CONSTRAINT oauth_grants_pkey PRIMARY KEY (id),
    CONSTRAINT oauth_grants_users_oauth_grants FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE INDEX oauthgrant_user_id ON public.oauth_grants USING btree (user_id);
CREATE INDEX oauthgrant_client_id ON public.oauth_grants USING btree (client_id);

CREATE TABLE public.oauth_grant_tokens (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    kind character varying NOT NULL CHECK (kind IN ('access', 'refresh')),
    token_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    grant_id uuid NOT NULL,
    CONSTRAINT oauth_grant_tokens_pkey PRIMARY KEY (id),
    CONSTRAINT oauth_grant_tokens_token_hash_key UNIQUE (token_hash),
    CONSTRAINT oauth_grant_tokens_oauth_grants_tokens FOREIGN KEY (grant_id) REFERENCES public.oauth_grants(id) ON DELETE CASCADE
);

CREATE TABLE public.mcp_audit_logs (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    grant_id uuid NOT NULL,
    client_name text NOT NULL,
    tool text NOT NULL,
    arguments text NOT NULL,
    status bigint NOT NULL,
    duration_ms bigint NOT NULL,
    created_at timestamp with time zone DEFAULT (now() AT TIME ZONE 'utc'::text) NOT NULL,
    user_id uuid NOT NULL,
    CONSTRAINT mcp_audit_logs_pkey PRIMARY KEY (id),
    CONSTRAINT mcp_audit_logs_users_mcp_audit_logs FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE INDEX mcpauditlog_created_at ON public.mcp_audit_logs USING btree (created_at);
CREATE INDEX mcpauditlog_user_id_created_at ON public.mcp_audit_logs USING btree (user_id, created_at);

CREATE TRIGGER handle_updated_at BEFORE UPDATE ON public.oauth_clients
    FOR EACH ROW EXECUTE PROCEDURE moddatetime (updated_at);
CREATE TRIGGER handle_updated_at BEFORE UPDATE ON public.oauth_grants
    FOR EACH ROW EXECUTE PROCEDURE moddatetime (updated_at);

ALTER TABLE public.oauth_clients ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.oauth_authorization_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.oauth_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.oauth_grant_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.mcp_audit_logs ENABLE ROW LEVEL SECURITY;
