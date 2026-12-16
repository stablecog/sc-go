package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool is an admin REST route offered to MCP clients. Its call is
// dispatched in process through the API router, so it validates, authorizes
// and answers exactly like the route does for the web app.
type tool struct {
	definition *mcp.Tool
	method     string
	path       string
	// write tools change something; read only connections are not offered them.
	write bool
	// superAdmin tools are hidden from gallery admins.
	superAdmin bool
	// fixed arguments are merged into every call, e.g. the action of ban-users.
	fixed    map[string]any
	resolved *jsonschema.Resolved
}

func (t *tool) offeredTo(c *caller) bool {
	if t.write && c.ReadOnly {
		return false
	}
	if t.superAdmin && !c.SuperAdmin {
		return false
	}
	return true
}

type toolOption func(*tool, *jsonschema.Schema)

// write marks a tool that changes something.
func write() toolOption {
	return func(t *tool, _ *jsonschema.Schema) {
		t.write = true
		t.definition.Annotations.ReadOnlyHint = false
		t.definition.Annotations.IdempotentHint = false
		t.definition.Annotations.DestructiveHint = ptr(false)
	}
}

// destructive marks a write that removes data or access.
func destructive() toolOption {
	return func(t *tool, _ *jsonschema.Schema) {
		t.write = true
		t.definition.Annotations.ReadOnlyHint = false
		t.definition.Annotations.IdempotentHint = false
		t.definition.Annotations.DestructiveHint = ptr(true)
	}
}

// idempotent marks a write whose repetition changes nothing further. It must
// come after write or destructive.
func idempotent() toolOption {
	return func(t *tool, _ *jsonschema.Schema) { t.definition.Annotations.IdempotentHint = true }
}

func superAdmin() toolOption {
	return func(t *tool, _ *jsonschema.Schema) { t.superAdmin = true }
}

func fixed(args map[string]any) toolOption {
	return func(t *tool, _ *jsonschema.Schema) { t.fixed = args }
}

func enum(property string, values ...string) toolOption {
	return func(_ *tool, s *jsonschema.Schema) {
		p := s.Properties[property]
		if p.Items != nil {
			p.Items.Enum = toAny(values)
			return
		}
		p.Enum = toAny(values)
	}
}

func maxItems(property string, n int) toolOption {
	return func(_ *tool, s *jsonschema.Schema) {
		s.Properties[property].MinItems = ptr(1)
		s.Properties[property].MaxItems = ptr(n)
	}
}

func uuidFormat(properties ...string) toolOption {
	return func(_ *tool, s *jsonschema.Schema) {
		for _, property := range properties {
			p := s.Properties[property]
			if p.Items != nil {
				p.Items.Format = "uuid"
			} else {
				p.Format = "uuid"
			}
		}
	}
}

func intRange(property string, min, max int) toolOption {
	return func(_ *tool, s *jsonschema.Schema) {
		s.Properties[property].Minimum = ptr(float64(min))
		s.Properties[property].Maximum = ptr(float64(max))
	}
}

// define builds a tool whose input is In. GET routes take the input as their
// query string, every other route as its JSON body.
func define[In any](name, title, description, method, path string, opts ...toolOption) *tool {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcp: tool %s: %v", name, err))
	}
	t := &tool{
		method: method,
		path:   path,
		definition: &mcp.Tool{
			Name:        name,
			Title:       title,
			Description: description,
			Annotations: &mcp.ToolAnnotations{
				Title:          title,
				ReadOnlyHint:   true,
				IdempotentHint: true,
				OpenWorldHint:  ptr(false),
			},
		},
	}
	for _, opt := range opts {
		opt(t, schema)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("mcp: tool %s: %v", name, err))
	}
	t.definition.InputSchema = schema
	t.resolved = resolved
	return t
}

// arguments validates the call's arguments against the tool's schema and
// merges in its fixed arguments.
func (t *tool) arguments(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var args map[string]any
	if err := decoder.Decode(&args); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	if args == nil {
		args = map[string]any{}
	}
	// The validator wants plain JSON values, not json.Number.
	var plain map[string]any
	if err := json.Unmarshal(raw, &plain); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	if plain == nil {
		plain = map[string]any{}
	}
	if err := t.resolved.Validate(plain); err != nil {
		return nil, fmt.Errorf("invalid arguments: %v", err)
	}
	for key, value := range t.fixed {
		args[key] = value
	}
	return args, nil
}

// request builds the in-process request for a call.
func (t *tool) request(args map[string]any) (*http.Request, error) {
	if t.method != http.MethodGet {
		body, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequest(t.method, t.path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	}
	query := url.Values{}
	for name, value := range args {
		switch v := value.(type) {
		case nil:
			continue
		case []any:
			parts := make([]string, 0, len(v))
			for _, item := range v {
				parts = append(parts, fmt.Sprint(item))
			}
			if len(parts) > 0 {
				query.Set(name, strings.Join(parts, ","))
			}
		default:
			if s := fmt.Sprint(v); s != "" {
				query.Set(name, s)
			}
		}
	}
	target := t.path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return http.NewRequest(http.MethodGet, target, nil)
}

func ptr[T any](v T) *T { return &v }

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// Tool inputs. Field names match the REST routes' query parameters and body
// fields exactly, since the arguments are passed through as they are.

type noInput struct{}

type listGenerationsInput struct {
	Search           string   `json:"search,omitempty" jsonschema:"Semantic search over prompts and images, e.g. 'red sports car'. Results are ordered by relevance instead of time."`
	GalleryStatus    []string `json:"gallery_status,omitempty" jsonschema:"Only outputs with these gallery statuses. Gallery admins can't list not_submitted outputs."`
	Username         []string `json:"username,omitempty" jsonschema:"Only outputs of these usernames"`
	ModelIDs         []string `json:"model_ids,omitempty" jsonschema:"Only outputs of these generation model IDs (see list-generation-models)"`
	WasAutoSubmitted *bool    `json:"was_auto_submitted,omitempty" jsonschema:"Only outputs that were (true) or were not (false) submitted to the gallery automatically"`
	StartDt          string   `json:"start_dt,omitempty" jsonschema:"Only outputs created at or after this ISO 8601 time"`
	EndDt            string   `json:"end_dt,omitempty" jsonschema:"Only outputs created before this ISO 8601 time"`
	Order            string   `json:"order,omitempty" jsonschema:"Time order, desc (newest first, the default) or asc"`
	PerPage          int      `json:"per_page,omitempty" jsonschema:"Page size, 1 to 300, default 50"`
	Cursor           string   `json:"cursor,omitempty" jsonschema:"The next value of the previous page"`
}

type outputIDInput struct {
	OutputID string `json:"output_id" jsonschema:"ID of the generation output"`
}

type reviewGalleryInput struct {
	GenerationOutputIDs []string `json:"generation_output_ids" jsonschema:"IDs of the generation outputs to update"`
	GalleryStatus       string   `json:"gallery_status" jsonschema:"New gallery status: approved shows the outputs in the public gallery, rejected keeps them out"`
}

type deleteGenerationsInput struct {
	GenerationOutputIDs []string `json:"generation_output_ids" jsonschema:"IDs of the generation outputs to delete"`
}

type listUsersInput struct {
	Search           string `json:"search,omitempty" jsonschema:"Search by email, username or user ID"`
	ActiveProductIDs string `json:"active_product_ids,omitempty" jsonschema:"Comma separated Stripe product IDs; only users subscribed to one of them"`
	Banned           *bool  `json:"banned,omitempty" jsonschema:"Only banned (true) or not banned (false) users"`
	PerPage          int    `json:"per_page,omitempty" jsonschema:"Page size, 1 to 300, default 50"`
	Cursor           string `json:"cursor,omitempty" jsonschema:"The next value of the previous page"`
}

type getUserInput struct {
	UserID   string `json:"user_id,omitempty" jsonschema:"The user's ID"`
	Email    string `json:"email,omitempty" jsonschema:"The user's email address"`
	Username string `json:"username,omitempty" jsonschema:"The user's username"`
}

type listUserOperationsInput struct {
	UserID  string `json:"user_id" jsonschema:"The user's ID"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"Page size, 1 to 300, default 50"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"The next value of the previous page"`
}

type banUsersInput struct {
	UserIDs    []string `json:"user_ids" jsonschema:"IDs of the users to ban"`
	DeleteData bool     `json:"delete_data,omitempty" jsonschema:"Also delete the users' data 24 hours from now. Unbanning before then cancels it."`
}

type unbanUsersInput struct {
	UserIDs []string `json:"user_ids" jsonschema:"IDs of the users to unban"`
}

type giftCreditsInput struct {
	UserID       string `json:"user_id" jsonschema:"ID of the user who gets the credits"`
	CreditTypeID string `json:"credit_type_id" jsonschema:"ID of the credit type to add (see list-credit-types)"`
}

type searchDomainsInput struct {
	Search string `json:"search" jsonschema:"Part of a domain name, e.g. 'mail' or 'tempmail.com'"`
}

type banDomainsInput struct {
	Domains    []string `json:"domains" jsonschema:"Email domains, e.g. tempmail.com"`
	DeleteData bool     `json:"delete_data,omitempty" jsonschema:"Also delete the data of the users banned with them 24 hours from now"`
}

type unbanDomainsInput struct {
	Domains []string `json:"domains" jsonschema:"Email domains, e.g. tempmail.com"`
}

type setBackendInput struct {
	Backend string `json:"backend" jsonschema:"sc-worker runs generations on Stablecog's own workers, runpod-serverless on RunPod"`
}

type statsInput struct {
	Hours int `json:"hours,omitempty" jsonschema:"Length of the activity window in hours, 1 to 2160, default 24"`
}

type updateModelInput struct {
	ModelID               string   `json:"model_id" jsonschema:"ID of the generation model (see list-generation-models)"`
	IsActive              *bool    `json:"is_active,omitempty" jsonschema:"Whether the model can be used for new generations"`
	IsHidden              *bool    `json:"is_hidden,omitempty" jsonschema:"Whether the model is hidden from the model picker"`
	IsDefault             *bool    `json:"is_default,omitempty" jsonschema:"Make this the default model. Setting true clears the flag on every other model."`
	RunpodActive          *bool    `json:"runpod_active,omitempty" jsonschema:"Whether this model's generations go to its RunPod endpoint"`
	DisplayWeight         *int     `json:"display_weight,omitempty" jsonschema:"Ordering weight in the model picker; higher comes first"`
	ShortName             *string  `json:"short_name,omitempty" jsonschema:"Short display name"`
	DefaultSchedulerID    string   `json:"default_scheduler_id,omitempty" jsonschema:"ID of the scheduler used when a request names none (see list-schedulers); it is added to the compatible schedulers"`
	SchedulerIDs          []string `json:"scheduler_ids,omitempty" jsonschema:"Replaces the compatible schedulers; the default one is always kept"`
	DefaultWidth          *int     `json:"default_width,omitempty" jsonschema:"Default image width"`
	DefaultHeight         *int     `json:"default_height,omitempty" jsonschema:"Default image height"`
	DefaultInferenceSteps *int     `json:"default_inference_steps,omitempty" jsonschema:"Default number of inference steps"`
}

type createSchedulerInput struct {
	ID           string `json:"id,omitempty" jsonschema:"ID for the new scheduler; a random one if left out"`
	NameInWorker string `json:"name_in_worker" jsonschema:"The scheduler's name as the worker knows it; jobs carry it to the worker, so the worker must support it"`
	IsActive     *bool  `json:"is_active,omitempty" jsonschema:"Default true"`
	IsHidden     *bool  `json:"is_hidden,omitempty" jsonschema:"Default false"`
}

type schedulerIDInput struct {
	SchedulerID string `json:"scheduler_id" jsonschema:"ID of the scheduler (see list-schedulers)"`
}

type createModelInput struct {
	ID                    string   `json:"id,omitempty" jsonschema:"ID for the new model; a random one if left out"`
	NameInWorker          string   `json:"name_in_worker" jsonschema:"The model's name as the worker knows it; jobs carry it to the worker, so it must match a model the worker serves"`
	ShortName             string   `json:"short_name" jsonschema:"Short display name"`
	DefaultSchedulerID    string   `json:"default_scheduler_id" jsonschema:"ID of the scheduler used when a request names none (see list-schedulers)"`
	SchedulerIDs          []string `json:"scheduler_ids,omitempty" jsonschema:"IDs of the other schedulers the model accepts; the default one is always included"`
	DefaultWidth          *int     `json:"default_width,omitempty" jsonschema:"Default image width, default 512"`
	DefaultHeight         *int     `json:"default_height,omitempty" jsonschema:"Default image height, default 512"`
	DefaultInferenceSteps *int     `json:"default_inference_steps,omitempty" jsonschema:"Default number of inference steps, default 25"`
	DisplayWeight         *int     `json:"display_weight,omitempty" jsonschema:"Ordering weight in the model picker; higher comes first"`
	IsActive              *bool    `json:"is_active,omitempty" jsonschema:"Whether it can be used for new generations, default true"`
	IsHidden              *bool    `json:"is_hidden,omitempty" jsonschema:"Whether it is hidden from the model lists, default true so it can be tried by ID first"`
}

type createGenerationInput struct {
	Prompt         string   `json:"prompt" jsonschema:"What to generate"`
	NegativePrompt string   `json:"negative_prompt,omitempty" jsonschema:"What to keep out of the image; models that don't use one ignore it"`
	ModelID        string   `json:"model_id,omitempty" jsonschema:"ID of the generation model (see list-generation-models); hidden and inactive ones work too. Default: the default model"`
	SchedulerID    string   `json:"scheduler_id,omitempty" jsonschema:"ID of the scheduler; default: the model's default scheduler"`
	Width          *int     `json:"width,omitempty" jsonschema:"Image width; default: the model's default width"`
	Height         *int     `json:"height,omitempty" jsonschema:"Image height; default: the model's default height"`
	GuidanceScale  *float64 `json:"guidance_scale,omitempty" jsonschema:"Guidance scale, 1 to 20, default 7; models that don't use guidance ignore it"`
	Seed           *int     `json:"seed,omitempty" jsonschema:"Seed for a repeatable image; random if left out"`
}

type modelIDInput struct {
	ModelID string `json:"model_id" jsonschema:"ID of the model"`
}

type createUpscaleModelInput struct {
	ID           string `json:"id,omitempty" jsonschema:"ID for the new model; a random one if left out"`
	NameInWorker string `json:"name_in_worker" jsonschema:"The model's name as the worker knows it; jobs carry it to the worker, so it must match a model the worker serves"`
	IsActive     *bool  `json:"is_active,omitempty" jsonschema:"Whether it can be used for new upscales, default true"`
	IsHidden     *bool  `json:"is_hidden,omitempty" jsonschema:"Whether it is hidden from the model list, default true so it can be tried by ID first"`
}

type updateUpscaleModelInput struct {
	ModelID   string `json:"model_id" jsonschema:"ID of the upscale model (see list-upscale-models)"`
	IsActive  *bool  `json:"is_active,omitempty" jsonschema:"Whether the model can be used for new upscales; requests naming an inactive one run on the default"`
	IsHidden  *bool  `json:"is_hidden,omitempty" jsonschema:"Whether the model is hidden from the model list"`
	IsDefault *bool  `json:"is_default,omitempty" jsonschema:"Make this the default upscale model. Setting true clears the flag on every other upscale model."`
}

type queryLogsInput struct {
	Applications []string `json:"applications,omitempty" jsonschema:"Only lines of these applications, e.g. sc-server or sc-worker (see list-log-sources)"`
	Workers      []string `json:"workers,omitempty" jsonschema:"Only lines of these worker names (see list-log-sources)"`
	Severities   []string `json:"severities,omitempty" jsonschema:"Only lines of these severities (see list-log-sources)"`
	Search       string   `json:"search,omitempty" jsonschema:"Case insensitive text the line must contain"`
	Query        string   `json:"query,omitempty" jsonschema:"A raw LogQL log query that replaces applications, workers, severities and search, e.g. {application=\"sc-server\"} |= \"panic\""`
	Since        string   `json:"since,omitempty" jsonschema:"How far back from end to look, as a duration like 15m, 1h or 24h. Default 1h, at most 7 days."`
	Start        string   `json:"start,omitempty" jsonschema:"Start of the range as an RFC 3339 time; overrides since"`
	End          string   `json:"end,omitempty" jsonschema:"End of the range as an RFC 3339 time, default now. To read further back, pass the oldest timestamp of the previous result."`
	Limit        int      `json:"limit,omitempty" jsonschema:"Maximum number of lines, 1 to 1000, default 100"`
	Direction    string   `json:"direction,omitempty" jsonschema:"backward (newest first, the default) or forward (oldest first)"`
}

type auditLogInput struct {
	UserID  string `json:"user_id,omitempty" jsonschema:"Only calls made by this admin"`
	Tool    string `json:"tool,omitempty" jsonschema:"Only calls of this tool, e.g. ban-users"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"Page size, 1 to 300, default 50"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"The next value of the previous page"`
}

var galleryStatuses = []string{"not_submitted", "submitted", "waiting_for_approval", "approved", "rejected"}

const maxIDsPerCall = 100

// allTools is every tool, in the order clients list them.
func allTools() []*tool {
	return []*tool{
		define[noInput]("whoami", "Who am I",
			"The signed in admin: user ID, email, username, roles (SUPER_ADMIN or GALLERY_ADMIN) and this connection's access (read or write). Call it first.",
			http.MethodGet, "/v1/admin/whoami"),

		// Gallery moderation
		define[listGenerationsInput]("list-generations", "List generations",
			"List generation outputs for moderation, newest first, with prompt, model, owner, gallery status and image URL. "+
				"The moderation queue is gallery_status=submitted. Results page with cursor: pass the next value of the previous page. total is only returned for the first page.",
			http.MethodGet, "/v1/admin/outputs",
			enum("gallery_status", galleryStatuses...), enum("order", "asc", "desc"), uuidFormat("model_ids"), intRange("per_page", 1, 300)),
		define[outputIDInput]("get-generation", "Get generation",
			"One generation output with its full prompt, negative prompt, settings, model, NSFW and aesthetic scores, gallery status and owner.",
			http.MethodGet, "/v1/admin/outputs/detail", uuidFormat("output_id")),
		define[reviewGalleryInput]("review-gallery", "Review gallery submissions",
			"Set the gallery status of generation outputs: approved publishes them in the public gallery, rejected keeps them out. Answers how many were updated.",
			http.MethodPut, "/v1/admin/gallery",
			write(), idempotent(), enum("gallery_status", galleryStatuses...), uuidFormat("generation_output_ids"), maxItems("generation_output_ids", maxIDsPerCall)),
		define[deleteGenerationsInput]("delete-generations", "Delete generations",
			"Delete generation outputs, removing them from their owner's history and the gallery. Confirm with the user before calling.",
			http.MethodDelete, "/v1/admin/outputs",
			destructive(), superAdmin(), uuidFormat("generation_output_ids"), maxItems("generation_output_ids", maxIDsPerCall)),

		// Users
		define[listUsersInput]("list-users", "List users",
			"Search users, newest first, with email, username, subscription, credits, roles and ban state. Results page with cursor: pass the next value of the previous page.",
			http.MethodGet, "/v1/admin/users", superAdmin(), intRange("per_page", 1, 300)),
		define[getUserInput]("get-user", "Get user",
			"One user by user_id, email or username: subscription, credits, roles, ban and deletion state, generation/upscale/voiceover counts and active API tokens.",
			http.MethodGet, "/v1/admin/users/detail", superAdmin(), uuidFormat("user_id")),
		define[listUserOperationsInput]("list-user-operations", "List user operations",
			"A user's generations, upscales and voiceovers, newest first, with status and the credits each cost. Use it to answer billing and usage questions.",
			http.MethodGet, "/v1/admin/users/operations", superAdmin(), uuidFormat("user_id"), intRange("per_page", 1, 300)),
		define[banUsersInput]("ban-users", "Ban users",
			"Ban users: they can no longer sign in or generate. With delete_data their data is deleted 24 hours later. Confirm with the user before calling. Answers how many were updated.",
			http.MethodPost, "/v1/admin/users/ban",
			destructive(), idempotent(), superAdmin(), fixed(map[string]any{"action": "ban"}), uuidFormat("user_ids"), maxItems("user_ids", maxIDsPerCall)),
		define[unbanUsersInput]("unban-users", "Unban users",
			"Lift bans, which also cancels scheduled data deletion that has not happened yet.",
			http.MethodPost, "/v1/admin/users/ban",
			write(), idempotent(), superAdmin(), fixed(map[string]any{"action": "unban"}), uuidFormat("user_ids"), maxItems("user_ids", maxIDsPerCall)),
		define[noInput]("list-credit-types", "List credit types",
			"The credit packs that can be gifted, with their IDs and amounts.",
			http.MethodGet, "/v1/admin/credit/types", superAdmin()),
		define[giftCreditsInput]("gift-credits", "Gift credits",
			"Add a credit pack to a user's account. Not idempotent: every call adds another pack.",
			http.MethodPost, "/v1/admin/credit/add", write(), superAdmin(), uuidFormat("user_id", "credit_type_id")),

		// Email domains
		define[searchDomainsInput]("search-banned-domains", "Search banned domains",
			"Search the banned (disposable) email domains. Sign ups from them are refused.",
			http.MethodGet, "/v1/admin/domains/disposable", superAdmin()),
		define[banDomainsInput]("ban-domains", "Ban email domains",
			"Ban email domains: new sign ups from them are refused and every existing user with an email on them is banned. Common providers like gmail.com can't be banned. Confirm with the user before calling. Answers how many users were banned.",
			http.MethodPost, "/v1/admin/domains/ban",
			destructive(), idempotent(), superAdmin(), fixed(map[string]any{"action": "ban"}), maxItems("domains", maxIDsPerCall)),
		define[unbanDomainsInput]("unban-domains", "Unban email domains",
			"Unban email domains and every user with an email on them.",
			http.MethodPost, "/v1/admin/domains/ban",
			write(), idempotent(), superAdmin(), fixed(map[string]any{"action": "unban"}), maxItems("domains", maxIDsPerCall)),

		// System
		define[statsInput]("get-stats", "Get stats",
			"User totals (users, subscribers, banned), all time output counters, and activity over the last hours: new and active users, generations/upscales/voiceovers by status, top failure reasons, generations per model and via the API, and average queue and generation time.",
			http.MethodGet, "/v1/admin/stats", superAdmin(), intRange("hours", 1, 2160)),
		define[noInput]("get-system-health", "Get system health",
			"The active generation backend, sc-worker health, queue length and age, generations/upscales/voiceovers in flight, and the health of every RunPod endpoint.",
			http.MethodGet, "/v1/admin/system/health", superAdmin()),
		define[setBackendInput]("set-generation-backend", "Set generation backend",
			"Switch where generations run. Takes effect for new generations at once. Confirm with the user before calling.",
			http.MethodPost, "/v1/admin/system/change-backend",
			write(), idempotent(), superAdmin(), enum("backend", "sc-worker", "runpod-serverless")),
		define[noInput]("list-generation-models", "List generation models",
			"Every generation model, hidden and inactive ones included, with its flags, RunPod routing and display weight.",
			http.MethodGet, "/v1/admin/models", superAdmin()),
		define[updateModelInput]("update-generation-model", "Update generation model",
			"Change a generation model's is_active, is_hidden, is_default, runpod_active, display_weight, short_name, default size and steps, default scheduler or compatible schedulers. Only the fields passed change. Other server instances pick it up within 15 seconds.",
			http.MethodPut, "/v1/admin/models", write(), idempotent(), superAdmin(), uuidFormat("model_id", "default_scheduler_id", "scheduler_ids"),
			intRange("default_width", 64, 4096), intRange("default_height", 64, 4096), intRange("default_inference_steps", 1, 500)),
		define[createModelInput]("create-generation-model", "Create generation model",
			"Add a generation model. It starts active but hidden, so it can be tried by its ID before it is listed; show it with update-generation-model. "+
				"The worker must already serve name_in_worker, or its jobs fail. The website lists its own models, so web users only see a new one after a frontend change. Other server instances pick it up within 15 seconds.",
			http.MethodPost, "/v1/admin/models",
			write(), superAdmin(), uuidFormat("id", "default_scheduler_id", "scheduler_ids"),
			intRange("default_width", 64, 4096), intRange("default_height", 64, 4096), intRange("default_inference_steps", 1, 500)),
		define[modelIDInput]("delete-generation-model", "Delete generation model",
			"Delete a generation model that has never been used. A model with generations is refused, because deleting it would delete them; deactivate and hide it with update-generation-model instead. The default model can't be deleted. Confirm with the user before calling.",
			http.MethodDelete, "/v1/admin/models", destructive(), superAdmin(), uuidFormat("model_id")),
		define[createGenerationInput]("create-generation", "Create generation",
			"Generate one image as the signed in admin and wait for it, through the same queue, worker, upload and webhook as users' generations. "+
				"Use it to try a model by ID before users can see it, hidden and inactive models included. Steps are the model's default_inference_steps. "+
				"It costs the admin one credit, stays private and is never submitted to the gallery. Answers the output's ID and image URL, or the worker's error. It can take up to 4 minutes when the queue is busy.",
			http.MethodPost, "/v1/admin/generate",
			write(), superAdmin(), uuidFormat("model_id", "scheduler_id"),
			intRange("width", 64, 1536), intRange("height", 64, 1536), intRange("seed", 0, 2147483647)),
		define[noInput]("list-schedulers", "List schedulers",
			"Every scheduler with its ID and name in the worker, for choosing a new generation model's schedulers.",
			http.MethodGet, "/v1/admin/schedulers", superAdmin()),
		define[createSchedulerInput]("create-scheduler", "Create scheduler",
			"Add a scheduler the worker supports. Models offer it once it is among their schedulers (create-generation-model or update-generation-model). Other server instances pick it up within 15 seconds.",
			http.MethodPost, "/v1/admin/schedulers", write(), superAdmin(), uuidFormat("id")),
		define[schedulerIDInput]("delete-scheduler", "Delete scheduler",
			"Delete a scheduler nothing uses. It is refused while any model lists it or any generation was made with it, since deleting it would delete those generations; take it off the models with update-generation-model first. The default scheduler can't be deleted. Confirm with the user before calling.",
			http.MethodDelete, "/v1/admin/schedulers", destructive(), superAdmin(), uuidFormat("scheduler_id")),
		define[noInput]("list-upscale-models", "List upscale models",
			"Every upscale model, hidden and inactive ones included, with its flags and RunPod routing.",
			http.MethodGet, "/v1/admin/upscale-models", superAdmin()),
		define[createUpscaleModelInput]("create-upscale-model", "Create upscale model",
			"Add an upscale model. It starts active but hidden, so it can be tried by its ID before it is listed. The worker must already serve name_in_worker, or its jobs fail. Other server instances pick it up within 15 seconds.",
			http.MethodPost, "/v1/admin/upscale-models", write(), superAdmin(), uuidFormat("id")),
		define[updateUpscaleModelInput]("update-upscale-model", "Update upscale model",
			"Change an upscale model's is_active, is_hidden or is_default. Only the fields passed change. Other server instances pick it up within 15 seconds.",
			http.MethodPut, "/v1/admin/upscale-models", write(), idempotent(), superAdmin(), uuidFormat("model_id")),
		define[modelIDInput]("delete-upscale-model", "Delete upscale model",
			"Delete an upscale model that has never been used. A model with upscales is refused, because deleting it would delete them; deactivate and hide it with update-upscale-model instead. The default model can't be deleted. Confirm with the user before calling.",
			http.MethodDelete, "/v1/admin/upscale-models", destructive(), superAdmin(), uuidFormat("model_id")),

		// Logs
		define[noInput]("list-log-sources", "List log sources",
			"The applications, worker names and severities that logged in the last 24 hours, for filtering query-logs.",
			http.MethodGet, "/v1/admin/logs/labels", superAdmin()),
		define[queryLogsInput]("query-logs", "Query logs",
			"Read log lines from Loki for the Stablecog server, workers and other services, newest first. Narrow with applications, workers, severities and search, or pass a raw LogQL query. truncated means there are more lines: move end back to the oldest timestamp returned.",
			http.MethodGet, "/v1/admin/logs", superAdmin(), enum("direction", "backward", "forward"), intRange("limit", 1, 1000)),

		// Audit
		define[auditLogInput]("list-mcp-audit-log", "List MCP audit log",
			"Every tool call made over this MCP server by any admin, newest first, with its arguments and HTTP status.",
			http.MethodGet, "/v1/admin/mcp/audit", superAdmin(), uuidFormat("user_id"), intRange("per_page", 1, 300)),
	}
}
