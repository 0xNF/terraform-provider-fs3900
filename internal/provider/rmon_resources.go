package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// RMON entries. Each is one config line that starts with a head naming the
// entry (`rmon event 5`), is replaced as a whole by sending it again, and
// is removed with `no <head>`.
//
// The switch comes with built-in entries that it does not print: for port N
// an alarm N, a statistics entry N and history entries 2N-1 and 2N. Using
// one of those indexes replaces the built-in entry, and deleting it then
// leaves a `no rmon ...` line in the config (under the port the built-in
// belonged to). The index ranges below therefore start above the built-ins
// of a 28-port switch.

const (
	rmonFirstAlarm   = 29
	rmonFirstStats   = 29
	rmonFirstHistory = 57
)

type entryFieldKind int

const (
	entryInt entryFieldKind = iota
	entryString
	entryBool
)

type entryField struct {
	name      string
	kind      entryFieldKind
	key       bool // identifies the entry: required, change replaces
	required  bool
	defInt    int64
	defString string
	min, max  int64
	re        *regexp.Regexp
	reMsg     string
	oneOf     []string
	sensitive bool
	desc      string
}

type entryVals map[string]attr.Value

func (v entryVals) i(name string) int64  { return v[name].(types.Int64).ValueInt64() }
func (v entryVals) s(name string) string { return v[name].(types.String).ValueString() }
func (v entryVals) b(name string) bool   { return v[name].(types.Bool).ValueBool() }

type entryResource struct {
	typeName string
	desc     string
	fields   []entryField
	// context is the config context of the line; nil for global.
	context func(v entryVals) []string
	head    func(v entryVals) string
	// rest is everything after the head, as sent and as printed.
	rest func(v entryVals) string
	// parse fills the non-key fields from the tokens after the head.
	parse func(tok []string, v entryVals)
	// importID fills the key fields from an import id.
	importID   func(id string, v entryVals) bool
	importHelp string
	client     *cli.Client
}

var (
	_ resource.ResourceWithConfigure   = (*entryResource)(nil)
	_ resource.ResourceWithImportState = (*entryResource)(nil)

	rmonWordRE = regexp.MustCompile(`^[!-~]{0,32}$`)
	rmonOIDRE  = regexp.MustCompile(`^\d+(\.\d+)+$`)
)

func (r *entryResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.typeName
}

func (r *entryResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := map[string]schema.Attribute{}
	for _, f := range r.fields {
		must := f.key || f.required
		switch f.kind {
		case entryInt:
			a := schema.Int64Attribute{Required: must, Optional: !must, Computed: !must, Description: f.desc,
				Validators: []validator.Int64{int64validator.Between(f.min, f.max)}}
			if !must {
				a.Default = int64default.StaticInt64(f.defInt)
			}
			if f.key {
				a.PlanModifiers = []planmodifier.Int64{int64planmodifier.RequiresReplace()}
			}
			attrs[f.name] = a
		case entryString:
			a := schema.StringAttribute{Required: must, Optional: !must, Computed: !must, Description: f.desc, Sensitive: f.sensitive}
			switch {
			case f.oneOf != nil:
				a.Validators = []validator.String{stringvalidator.OneOf(f.oneOf...)}
			case f.re != nil:
				a.Validators = []validator.String{stringvalidator.RegexMatches(f.re, f.reMsg)}
			}
			if !must {
				a.Default = stringdefault.StaticString(f.defString)
			}
			if f.key {
				a.PlanModifiers = []planmodifier.String{stringplanmodifier.RequiresReplace()}
			}
			attrs[f.name] = a
		case entryBool:
			attrs[f.name] = schema.BoolAttribute{Optional: true, Computed: true, Description: f.desc, Default: booldefault.StaticBool(false)}
		}
	}
	resp.Schema = schema.Schema{Description: r.desc + configOnlyNote + " Import with " + r.importHelp + ".", Attributes: attrs}
}

func (r *entryResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// load reads every field from a plan or state.
func (r *entryResource) load(ctx context.Context, get func(context.Context, path.Path, interface{}) diag.Diagnostics, diags *diag.Diagnostics) entryVals {
	v := entryVals{}
	for _, f := range r.fields {
		switch f.kind {
		case entryInt:
			var x types.Int64
			diags.Append(get(ctx, path.Root(f.name), &x)...)
			v[f.name] = x
		case entryString:
			var x types.String
			diags.Append(get(ctx, path.Root(f.name), &x)...)
			v[f.name] = x
		case entryBool:
			var x types.Bool
			diags.Append(get(ctx, path.Root(f.name), &x)...)
			v[f.name] = x
		}
	}
	return v
}

// find returns the entry as the switch has it (key fields copied from v),
// or nil if there is none.
func (r *entryResource) find(ctx context.Context, v entryVals) (entryVals, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, err
	}
	where := ""
	if c := r.context(v); len(c) > 0 {
		where = c[0]
	}
	head := r.head(v)
	for _, l := range rc.LinesIn(where) {
		l = cli.NormalizeLine(l)
		if l != head && !strings.HasPrefix(l, head+" ") {
			continue
		}
		out := entryVals{}
		for _, f := range r.fields {
			switch {
			case f.key:
				out[f.name] = v[f.name]
			case f.kind == entryInt:
				out[f.name] = types.Int64Value(f.defInt)
			case f.kind == entryString:
				out[f.name] = types.StringValue(f.defString)
			default:
				out[f.name] = types.BoolValue(false)
			}
		}
		r.parse(strings.Fields(strings.TrimPrefix(l, head)), out)
		return out, nil
	}
	return nil, nil
}

func (r *entryResource) line(v entryVals) string {
	return strings.TrimSpace(r.head(v) + " " + r.rest(v))
}

// put sends the entry and stores what the switch then reports.
func (r *entryResource) put(ctx context.Context, want entryVals, state interface {
	SetAttribute(context.Context, path.Path, interface{}) diag.Diagnostics
}, diags *diag.Diagnostics) {
	if err := r.client.Configure(ctx, r.context(want), []string{r.line(want)}); err != nil {
		diags.AddError("Cannot configure "+r.typeName, err.Error())
		return
	}
	have, err := r.find(ctx, want)
	if err != nil || have == nil {
		diags.AddError(r.typeName+" missing after the change", fmt.Sprintf("The switch accepted %q but does not list the entry (%v).", r.head(want), err))
		return
	}
	if r.line(have) != r.line(want) {
		diags.AddError(r.typeName+" differs after the change", fmt.Sprintf("Sent %q, the switch now has %q.", r.head(want), r.head(have)+" ..."))
		return
	}
	for name, val := range have {
		diags.Append(state.SetAttribute(ctx, path.Root(name), val)...)
	}
}

func (r *entryResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	want := r.load(ctx, req.Plan.GetAttribute, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if have, err := r.find(ctx, want); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if have != nil {
		resp.Diagnostics.AddError("Entry already exists", fmt.Sprintf("%q is already configured. Import it instead.", r.head(want)))
		return
	}
	r.put(ctx, want, &resp.State, &resp.Diagnostics)
}

func (r *entryResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	want := r.load(ctx, req.Plan.GetAttribute, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.put(ctx, want, &resp.State, &resp.Diagnostics)
}

func (r *entryResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	v := r.load(ctx, req.State.GetAttribute, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	have, err := r.find(ctx, v)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if have == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	for name, val := range have {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), val)...)
	}
}

func (r *entryResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	v := r.load(ctx, req.State.GetAttribute, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if have, err := r.find(ctx, v); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if have == nil {
		return
	}
	if err := r.client.Configure(ctx, r.context(v), []string{"no " + r.head(v)}); err != nil {
		resp.Diagnostics.AddError("Cannot delete "+r.typeName, err.Error())
		return
	}
	if have, err := r.find(ctx, v); err != nil || have != nil {
		resp.Diagnostics.AddError(r.typeName+" still present", fmt.Sprintf("The switch still lists %q (%v).", r.head(v), err))
	}
}

func (r *entryResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	v := entryVals{}
	if !r.importID(req.ID, v) {
		resp.Diagnostics.AddError("Invalid import id", "Expected "+r.importHelp+".")
		return
	}
	for name, val := range v {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), val)...)
	}
}

// ------------------------------------------------------------- the entries

func noContext(entryVals) []string { return nil }

func portContext(v entryVals) []string { return []string{"interface ethernet " + v.s("port")} }

// indexID reads an import id that is just the index.
func indexID(min int64) func(string, entryVals) bool {
	return func(id string, v entryVals) bool {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n < min || n > 65535 {
			return false
		}
		v["index"] = types.Int64Value(n)
		return true
	}
}

// portIndexID reads `<port>:<index>`.
func portIndexID(min int64) func(string, entryVals) bool {
	return func(id string, v entryVals) bool {
		port, idx, ok := strings.Cut(id, ":")
		if !ok || !portNameRE.MatchString(port) || !indexID(min)(idx, v) {
			return false
		}
		v["port"] = types.StringValue(port)
		return true
	}
}

// option appends ` <word> <value>` for a value that is set.
func option(b *strings.Builder, word, value string) {
	if value != "" {
		b.WriteString(" " + word + " " + value)
	}
}

func rmonOwner() entryField {
	return entryField{name: "owner", kind: entryString, re: rmonWordRE, reMsg: "must be one word", desc: "Free-text owner of the entry, one word."}
}

func rmonIndex(min int64, what string) entryField {
	return entryField{name: "index", kind: entryInt, key: true, min: min, max: 65535,
		desc: fmt.Sprintf("Index of the entry, %d-65535. %s", min, what)}
}

func rmonPort() entryField {
	return entryField{name: "port", kind: entryString, key: true, re: portNameRE, reMsg: "must look like 1/5", desc: "Ethernet port, e.g. `1/9`."}
}

func newRMONEventResource() resource.Resource {
	return &entryResource{
		typeName: "rmon_event",
		desc:     "An RMON event: what happens when an alarm that names it crosses a threshold.",
		fields: []entryField{
			rmonIndex(1, "Events have no built-in entries."),
			{name: "log", kind: entryBool, desc: "Write an entry to the RMON log."},
			{name: "trap_community", kind: entryString, re: rmonWordRE, reMsg: "must be one word", sensitive: true,
				desc: "Send an SNMP trap with this community; \"\" for no trap."},
			{name: "description", kind: entryString, re: rmonWordRE, reMsg: "must be one word", desc: "Comment, one word."},
			rmonOwner(),
		},
		context: noContext,
		head:    func(v entryVals) string { return fmt.Sprintf("rmon event %d", v.i("index")) },
		rest: func(v entryVals) string {
			var b strings.Builder
			if v.b("log") {
				b.WriteString(" log")
			}
			option(&b, "trap", v.s("trap_community"))
			option(&b, "description", v.s("description"))
			option(&b, "owner", v.s("owner"))
			return strings.TrimSpace(b.String())
		},
		parse: func(tok []string, v entryVals) {
			for i := 0; i < len(tok); i++ {
				switch {
				case tok[i] == "log":
					v["log"] = types.BoolValue(true)
				case i+1 < len(tok) && tok[i] == "trap":
					i++
					v["trap_community"] = types.StringValue(tok[i])
				case i+1 < len(tok) && tok[i] == "description":
					i++
					v["description"] = types.StringValue(tok[i])
				case i+1 < len(tok) && tok[i] == "owner":
					i++
					v["owner"] = types.StringValue(tok[i])
				}
			}
		},
		importID:   indexID(1),
		importHelp: "the index",
	}
}

func newRMONAlarmResource() resource.Resource {
	return &entryResource{
		typeName: "rmon_alarm",
		desc: "An RMON alarm: samples one counter and triggers events when it crosses a threshold. " +
			"Indexes 1-28 are the switch's built-in per-port alarms and are not managed.",
		fields: []entryField{
			rmonIndex(rmonFirstAlarm, "Lower indexes are built-in alarms, one per port."),
			{name: "variable", kind: entryString, required: true, re: rmonOIDRE, reMsg: "must be a numeric OID", desc: "OID of the counter to sample, e.g. `1.3.6.1.2.1.2.2.1.10.9`."},
			{name: "interval", kind: entryInt, required: true, min: 1, max: 31622400, desc: "Seconds between samples."},
			{name: "sample_type", kind: entryString, oneOf: []string{"absolute", "delta"}, defString: "delta", desc: "`delta` (default) compares the change between samples, `absolute` the value."},
			{name: "rising_threshold", kind: entryInt, required: true, min: 0, max: 2147483647, desc: "Rising threshold."},
			{name: "rising_event", kind: entryInt, min: 0, max: 65535, desc: "Index of the fs3900_rmon_event triggered on rising; 0 (default) for none. The switch does not check that it exists."},
			{name: "falling_threshold", kind: entryInt, required: true, min: 0, max: 2147483647, desc: "Falling threshold."},
			{name: "falling_event", kind: entryInt, min: 0, max: 65535, desc: "Index of the event triggered on falling; 0 (default) for none."},
			rmonOwner(),
		},
		context: noContext,
		head:    func(v entryVals) string { return fmt.Sprintf("rmon alarm %d", v.i("index")) },
		rest: func(v entryVals) string {
			var b strings.Builder
			fmt.Fprintf(&b, "%s %d %s rising-threshold %d %d falling-threshold %d %d", v.s("variable"), v.i("interval"), v.s("sample_type"),
				v.i("rising_threshold"), v.i("rising_event"), v.i("falling_threshold"), v.i("falling_event"))
			option(&b, "owner", v.s("owner"))
			return b.String()
		},
		parse: func(tok []string, v entryVals) {
			num := func(s string) attr.Value { n, _ := strconv.ParseInt(s, 10, 64); return types.Int64Value(n) }
			if len(tok) < 9 {
				return
			}
			v["variable"], v["interval"], v["sample_type"] = types.StringValue(tok[0]), num(tok[1]), types.StringValue(tok[2])
			v["rising_threshold"], v["rising_event"] = num(tok[4]), num(tok[5])
			v["falling_threshold"], v["falling_event"] = num(tok[7]), num(tok[8])
			if len(tok) == 11 && tok[9] == "owner" {
				v["owner"] = types.StringValue(tok[10])
			}
		},
		importID:   indexID(rmonFirstAlarm),
		importHelp: "the index",
	}
}

func newRMONHistoryResource() resource.Resource {
	return &entryResource{
		typeName: "rmon_history",
		desc: "An RMON history collection on a port: periodic samples of its counters. " +
			"Indexes 1-56 are the switch's built-in collections (two per port) and are not managed.",
		fields: []entryField{
			rmonPort(),
			rmonIndex(rmonFirstHistory, "Lower indexes are built-in collections."),
			{name: "buckets", kind: entryInt, min: 1, max: 65535, defInt: 50, desc: "Number of samples kept. Default 50."},
			{name: "interval", kind: entryInt, min: 1, max: 3600, defInt: 1800, desc: "Seconds per sample. Default 1800."},
			rmonOwner(),
		},
		context: portContext,
		head:    func(v entryVals) string { return fmt.Sprintf("rmon collection history %d", v.i("index")) },
		rest: func(v entryVals) string {
			var b strings.Builder
			option(&b, "owner", v.s("owner"))
			fmt.Fprintf(&b, " buckets %d interval %d", v.i("buckets"), v.i("interval"))
			return strings.TrimSpace(b.String())
		},
		parse: func(tok []string, v entryVals) {
			for i := 0; i+1 < len(tok); i += 2 {
				switch tok[i] {
				case "owner":
					v["owner"] = types.StringValue(tok[i+1])
				case "buckets", "interval":
					n, _ := strconv.ParseInt(tok[i+1], 10, 64)
					v[tok[i]] = types.Int64Value(n)
				}
			}
		},
		importID:   portIndexID(rmonFirstHistory),
		importHelp: "`<port>:<index>`, e.g. `1/9:60`",
	}
}

func newRMONStatisticsResource() resource.Resource {
	return &entryResource{
		typeName: "rmon_statistics",
		desc:     "An RMON statistics collection on a port. Indexes 1-28 are the switch's built-in collections (one per port) and are not managed.",
		fields: []entryField{
			rmonPort(),
			rmonIndex(rmonFirstStats, "Lower indexes are built-in collections."),
			rmonOwner(),
		},
		context: portContext,
		head:    func(v entryVals) string { return fmt.Sprintf("rmon collection stats %d", v.i("index")) },
		rest: func(v entryVals) string {
			var b strings.Builder
			option(&b, "owner", v.s("owner"))
			return strings.TrimSpace(b.String())
		},
		parse: func(tok []string, v entryVals) {
			if len(tok) == 2 && tok[0] == "owner" {
				v["owner"] = types.StringValue(tok[1])
			}
		},
		importID:   portIndexID(rmonFirstStats),
		importHelp: "`<port>:<index>`, e.g. `1/9:30`",
	}
}
