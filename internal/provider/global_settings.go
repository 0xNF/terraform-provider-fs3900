package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// A globalSettings resource is a singleton over a few lines of the global
// configuration, described by a table of fields. Like fs3900_interface it
// adopts what exists: an argument that is not set is read, never written,
// and destroying the resource leaves the switch as it is.

type fieldKind int

const (
	// flagField: a line that is present when on and absent when off,
	// e.g. `ntp client`. Turned off with `no <line>`.
	flagField fieldKind = iota
	// defaultOnField: on unless `no <line>` is present, e.g. `service http
	// enable`. The switch prints only the negated form.
	defaultOnField
	// valueField: `<prefix> <value>`, at most one. "" means not set;
	// removed with `no <prefix>`.
	valueField
	// intField: `<prefix> <n>`, absent at its default. Set back to the
	// default with `no <prefix>`.
	intField
	// listField: `<prefix> <value>`, any number. Removed one by one with
	// `no <prefix> <value>`.
	listField
	// wordsField: `<prefix> <word>...` holding a set of keywords that can
	// be added to but only removed all together with `no <prefix>`
	// (`ip arp inspection validate`). The switch prints one line per word.
	wordsField
)

type settingField struct {
	name        string
	kind        fieldKind
	line        string // the whole line for a flag, the prefix otherwise
	description string
	// oneWord restricts values to a single token (addresses, names).
	oneWord bool
	// stripSuffix is removed from values when reading: a default the
	// switch appends, e.g. " port 514" on syslog servers.
	stripSuffix string
	// refuseOff, if set, is the reason this flag may not be turned off.
	refuseOff string
	// def is what an absent line means: the number for an intField, and
	// for a valueField a named default that is set by name, there being
	// no `no` form (`spanning-tree mode rstp`).
	def      string
	min, max int64 // intField range
	// merged: a listField of VLAN ids that the switch prints as one line
	// with a list, `dhcp snooping vlan 1,2000`, though each is set and
	// removed on its own.
	merged bool
	// template makes several intFields share one line: a format with
	// one %d per member, in table order; slot is this field's position.
	// line is then the part that `no` takes to reset them all.
	template string
	slot     int
	// removeStrip is cut off the end of a listField value in its `no`
	// form (` static` of an ARP inspection filter).
	removeStrip string
	// above names the intField this one must stay greater than (a high
	// and a low threshold). The switch refuses a value that crosses the
	// other one, so when both change they are sent in the order that
	// never crosses. The lower field must come later in the table.
	above string
	// stripAfter cuts a value at this text when reading: a part the
	// switch prints that is not managed (` description ` of a voice OUI).
	stripAfter string
	// pattern, if set, replaces the one-word or one-line check of values.
	pattern    *regexp.Regexp
	patternMsg string
	oneOf      []string // valueField: allowed values
}

func (f settingField) defInt() int64 {
	n, _ := strconv.ParseInt(f.def, 10, 64)
	return n
}

type globalSettings struct {
	typeName    string // without the provider prefix
	description string
	// configOnly marks a feature whose effect was never observed on the
	// real switch; see configOnlyNote.
	configOnly bool
	fields     []settingField
	// key, if set, makes this one resource per number (a VLAN id) instead
	// of a singleton: every field line holds one %d for it, and destroying
	// the resource puts the fields back to their defaults.
	key    *settingKey
	client *cli.Client
}

type settingKey struct {
	name, description string
	min, max          int64
}

// fieldsFor returns the fields with the key filled into their lines.
func (g *globalSettings) fieldsFor(id int64) []settingField {
	if g.key == nil {
		return g.fields
	}
	out := make([]settingField, len(g.fields))
	for i, f := range g.fields {
		f.line = fmt.Sprintf(f.line, id)
		out[i] = f
	}
	return out
}

// keyOf reads the key from a plan or state; 0 for a singleton.
func (g *globalSettings) keyOf(ctx context.Context, get func(context.Context, path.Path, interface{}) diag.Diagnostics, diags *diag.Diagnostics) int64 {
	if g.key == nil {
		return 0
	}
	var id types.Int64
	diags.Append(get(ctx, path.Root(g.key.name), &id)...)
	return id.ValueInt64()
}

var (
	_ resource.ResourceWithConfigure   = (*globalSettings)(nil)
	_ resource.ResourceWithImportState = (*globalSettings)(nil)

	oneWordRE  = regexp.MustCompile(`^\S+$`)
	aclRuleRE  = regexp.MustCompile(`^(permit|deny)( \S+)+$`)
	oneLineRE  = regexp.MustCompile(`^([^\s"]( ?[^\s"])*)?$`)
	oneLineMsg = "must be on one line, without double quotes or leading, trailing or repeated spaces"
)

func (g *globalSettings) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + g.typeName
}

func (g *globalSettings) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:      true,
			Description:   idDescription,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
	}
	if g.key != nil {
		attrs[g.key.name] = schema.Int64Attribute{
			Required:      true,
			Description:   fmt.Sprintf("%s, %d-%d.", g.key.description, g.key.min, g.key.max),
			Validators:    []validator.Int64{int64validator.Between(g.key.min, g.key.max)},
			PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
		}
	}
	for _, f := range g.fields {
		f.line = strings.ReplaceAll(f.line, "%d", "N")
		re, msg := oneLineRE, oneLineMsg
		if f.oneWord {
			re, msg = oneWordRE, "must be a single word"
		}
		if f.pattern != nil {
			re, msg = f.pattern, f.patternMsg
		}
		switch f.kind {
		case flagField, defaultOnField:
			attrs[f.name] = schema.BoolAttribute{
				Optional: true, Computed: true,
				Description:   f.description + " (`" + f.line + "`)",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			}
		case valueField:
			a := schema.StringAttribute{
				Optional: true, Computed: true,
				Description:   f.description + " (`" + f.line + " ...`). Set to \"\" to remove it.",
				Validators:    []validator.String{stringvalidator.Any(stringvalidator.OneOf(""), stringvalidator.RegexMatches(re, msg))},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			}
			if f.oneOf != nil && f.def != "" {
				a.Description = f.description + " (`" + f.line + " ...`): " + strings.Join(f.oneOf, ", ") + ". Default " + f.def + "."
				a.Validators = []validator.String{stringvalidator.OneOf(f.oneOf...)}
			} else if f.oneOf != nil {
				a.Description = f.description + " (`" + f.line + " ...`): " + strings.Join(f.oneOf, ", ") + ", or \"\" to remove it."
				a.Validators = []validator.String{stringvalidator.OneOf(append([]string{""}, f.oneOf...)...)}
			}
			attrs[f.name] = a
		case intField:
			attrs[f.name] = schema.Int64Attribute{
				Optional: true, Computed: true,
				Description:   fmt.Sprintf("%s (`%s ...`), %d-%d. Default %s.", f.description, f.line, f.min, f.max, f.def),
				Validators:    []validator.Int64{int64validator.Between(f.min, f.max)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			}
		case wordsField:
			attrs[f.name] = schema.SetAttribute{
				ElementType: types.StringType,
				Optional:    true, Computed: true,
				Description:   f.description + " (`" + f.line + " ...`): any of " + strings.Join(f.oneOf, ", ") + ".",
				Validators:    []validator.Set{setvalidator.ValueStringsAre(stringvalidator.OneOf(f.oneOf...))},
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			}
		case listField:
			attrs[f.name] = schema.SetAttribute{
				ElementType: types.StringType,
				Optional:    true, Computed: true,
				Description:   f.description + " (`" + f.line + " ...`), managed exactly: entries are added and removed to match.",
				Validators:    []validator.Set{setvalidator.ValueStringsAre(stringvalidator.RegexMatches(re, msg))},
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			}
		}
	}
	desc := g.description
	if g.configOnly {
		desc += configOnlyNote
	}
	if g.key != nil {
		resp.Schema = schema.Schema{
			Description: desc + " An argument that is not set is not managed; its current value is only read. " +
				"Destroying the resource puts every setting back to its default. Import with the number.",
			Attributes: attrs,
		}
		return
	}
	resp.Schema = schema.Schema{
		Description: desc + " There is one of these per switch. An argument that is not set is not managed; " +
			"its current value is only read. Destroying the resource leaves the switch unchanged. Import with any id.",
		Attributes: attrs,
	}
}

func (g *globalSettings) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	g.client = c
}

// valuesOf returns the remainders of the global lines `<prefix> <value>`.
func valuesOf(rc *cli.RunningConfig, prefix string) []string {
	out := []string{} // never nil: an empty list must read as empty, not null
	for _, l := range rc.LinesIn("") {
		if v, ok := strings.CutPrefix(l, prefix+" "); ok {
			out = append(out, v)
		}
	}
	return out
}

// tupleOf returns the numbers of the global line that matches a template
// of %d verbs, or nil.
func tupleOf(rc *cli.RunningConfig, tmpl string) []int64 {
	want := strings.Fields(tmpl)
	for _, l := range rc.LinesIn("") {
		f := strings.Fields(l)
		if len(f) != len(want) {
			continue
		}
		var nums []int64
		for i := range f {
			if want[i] == "%d" {
				n, err := strconv.ParseInt(f[i], 10, 64)
				if err != nil {
					nums = nil
					break
				}
				nums = append(nums, n)
			} else if f[i] != want[i] {
				nums = nil
				break
			}
		}
		if nums != nil {
			return nums
		}
	}
	return nil
}

// unquote strips the double quotes the switch puts around a value that
// contains spaces (`snmp-server system-location "Lab test"`).
func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1]
	}
	return v
}

func hasLine(rc *cli.RunningConfig, line string) bool {
	for _, l := range rc.LinesIn("") {
		if l == line {
			return true
		}
	}
	return false
}

// read returns the current value of every field.
func (g *globalSettings) read(ctx context.Context, key int64, diags *diag.Diagnostics) map[string]attr.Value {
	rc, err := g.client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return nil
	}
	out := map[string]attr.Value{"id": types.StringValue(g.typeName)}
	if g.key != nil {
		out["id"] = types.StringValue(strconv.FormatInt(key, 10))
		out[g.key.name] = types.Int64Value(key)
	}
	for _, f := range g.fieldsFor(key) {
		switch f.kind {
		case flagField:
			out[f.name] = types.BoolValue(hasLine(rc, f.line))
		case defaultOnField:
			out[f.name] = types.BoolValue(!hasLine(rc, "no "+f.line))
		case valueField:
			v := f.def
			for _, val := range valuesOf(rc, f.line) {
				if f.oneWord && strings.Contains(val, " ") {
					continue // a longer line with the same prefix
				}
				v = unquote(val)
				break
			}
			out[f.name] = types.StringValue(v)
		case intField:
			n := f.defInt()
			if f.template != "" {
				if t := tupleOf(rc, f.template); t != nil {
					n = t[f.slot]
				}
				out[f.name] = types.Int64Value(n)
				continue
			}
			if vals := valuesOf(rc, f.line); len(vals) > 0 {
				if v, err := strconv.ParseInt(vals[0], 10, 64); err == nil {
					n = v
				}
			}
			out[f.name] = types.Int64Value(n)
		case wordsField:
			vals := []string{}
			for _, v := range valuesOf(rc, f.line) {
				vals = append(vals, strings.Fields(v)...)
			}
			set, d := types.SetValueFrom(ctx, types.StringType, vals)
			diags.Append(d...)
			out[f.name] = set
		case listField:
			vals := []string{}
			for _, v := range valuesOf(rc, f.line) {
				v = strings.TrimSuffix(v, f.stripSuffix)
				if f.stripAfter != "" {
					v, _, _ = strings.Cut(v, f.stripAfter)
				}
				switch {
				case f.merged:
					ids, err := cli.ParseVLANList(v)
					if err != nil {
						continue // a longer line with the same prefix
					}
					for _, id := range ids {
						vals = append(vals, strconv.Itoa(id))
					}
				case f.oneWord && strings.Contains(v, " "):
					// A longer line with the same prefix, e.g.
					// `ip igmp snooping vlan 5 mrouter ...`.
				default:
					vals = append(vals, v)
				}
			}
			set, d := types.SetValueFrom(ctx, types.StringType, vals)
			diags.Append(d...)
			out[f.name] = set
		}
	}
	return out
}

func (g *globalSettings) store(ctx context.Context, state *tfsdk.State, values map[string]attr.Value, diags *diag.Diagnostics) {
	for name, v := range values {
		diags.Append(state.SetAttribute(ctx, path.Root(name), v)...)
	}
}

// apply sends the commands that move the switch from its current values to
// the known values of the plan, then stores what the switch reports.
func (g *globalSettings) apply(ctx context.Context, plan tfsdk.Plan, state *tfsdk.State, diags *diag.Diagnostics) {
	key := g.keyOf(ctx, plan.GetAttribute, diags)
	cur := g.read(ctx, key, diags)
	if diags.HasError() {
		return
	}
	var cmds []string
	sentAt, wanted, tupleChanged := map[string]int{}, map[string]int64{}, map[string]bool{}
	for _, f := range g.fieldsFor(key) {
		switch f.kind {
		case flagField, defaultOnField:
			var want types.Bool
			diags.Append(plan.GetAttribute(ctx, path.Root(f.name), &want)...)
			if known(want) && !want.ValueBool() && f.refuseOff != "" {
				diags.AddAttributeError(path.Root(f.name), "Refusing to turn this off", f.refuseOff)
				continue
			}
			if !known(want) || want.Equal(cur[f.name]) {
				continue
			}
			if want.ValueBool() {
				cmds = append(cmds, f.line)
			} else {
				cmds = append(cmds, "no "+f.line)
			}
		case valueField:
			var want types.String
			diags.Append(plan.GetAttribute(ctx, path.Root(f.name), &want)...)
			if !known(want) || want.Equal(cur[f.name]) {
				continue
			}
			if want.ValueString() == "" {
				cmds = append(cmds, "no "+f.line)
			} else {
				cmds = append(cmds, f.line+" "+want.ValueString())
			}
		case intField:
			var want types.Int64
			diags.Append(plan.GetAttribute(ctx, path.Root(f.name), &want)...)
			if !known(want) || want.Equal(cur[f.name]) {
				continue
			}
			if f.template != "" {
				tupleChanged[f.template] = true
				wanted[f.name] = want.ValueInt64()
				continue
			}
			sentAt[f.name], wanted[f.name] = len(cmds), want.ValueInt64()
			if want.ValueInt64() == f.defInt() {
				cmds = append(cmds, "no "+f.line)
			} else {
				cmds = append(cmds, fmt.Sprintf("%s %d", f.line, want.ValueInt64()))
			}
		case wordsField:
			var want types.Set
			diags.Append(plan.GetAttribute(ctx, path.Root(f.name), &want)...)
			if !known(want) || want.Equal(cur[f.name]) {
				continue
			}
			var wantVals []string
			diags.Append(want.ElementsAs(ctx, &wantVals, false)...)
			sort.Strings(wantVals)
			if len(cur[f.name].(types.Set).Elements()) > 0 {
				cmds = append(cmds, "no "+f.line)
			}
			if len(wantVals) > 0 {
				cmds = append(cmds, f.line+" "+strings.Join(wantVals, " "))
			}
		case listField:
			var want types.Set
			diags.Append(plan.GetAttribute(ctx, path.Root(f.name), &want)...)
			if !known(want) {
				continue
			}
			var wantVals, haveVals []string
			diags.Append(want.ElementsAs(ctx, &wantVals, false)...)
			diags.Append(cur[f.name].(types.Set).ElementsAs(ctx, &haveVals, false)...)
			sort.Strings(wantVals)
			sort.Strings(haveVals)
			in := func(list []string, v string) bool {
				i := sort.SearchStrings(list, v)
				return i < len(list) && list[i] == v
			}
			// Remove before add: the switch's lists are short (it holds
			// three NTP servers and answers "Fail to set NTP server" to
			// a fourth), so replacing a full list only fits this way.
			for _, v := range haveVals {
				if !in(wantVals, v) {
					cmds = append(cmds, "no "+f.line+" "+strings.TrimSuffix(v, f.removeStrip))
				}
			}
			for _, v := range wantVals {
				if !in(haveVals, v) {
					cmds = append(cmds, f.line+" "+v)
				}
			}
		}
	}
	// Fields sharing a line are sent together, the unchanged ones with
	// their current values.
	for tmpl := range tupleChanged {
		var args []any
		reset, allDefault := "", true
		for _, f := range g.fieldsFor(key) {
			if f.template != tmpl {
				continue
			}
			n, ok := wanted[f.name]
			if !ok {
				n = cur[f.name].(types.Int64).ValueInt64()
			}
			args, reset, allDefault = append(args, n), f.line, allDefault && n == f.defInt()
		}
		if allDefault {
			cmds = append(cmds, "no "+reset)
		} else {
			cmds = append(cmds, fmt.Sprintf(tmpl, args...))
		}
	}
	// A high threshold going to or below the current low one has to wait
	// until the low one has moved.
	for _, f := range g.fields {
		hi, okHi := sentAt[f.name]
		lo, okLo := sentAt[f.above]
		if f.above == "" || !okHi || !okLo {
			continue
		}
		if curLow, ok := cur[f.above].(types.Int64); ok && wanted[f.name] <= curLow.ValueInt64() && hi < lo {
			cmds[hi], cmds[lo] = cmds[lo], cmds[hi]
		}
	}
	if diags.HasError() {
		return
	}
	if err := g.client.Configure(ctx, nil, cmds); err != nil {
		diags.AddError(fmt.Sprintf("Cannot configure %s", g.typeName), err.Error())
		// Fall through and record what the switch has now.
	}
	g.store(ctx, state, g.read(ctx, key, diags), diags)
}

func (g *globalSettings) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	g.apply(ctx, req.Plan, &resp.State, &resp.Diagnostics)
}

func (g *globalSettings) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	g.apply(ctx, req.Plan, &resp.State, &resp.Diagnostics)
}

func (g *globalSettings) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	key := g.keyOf(ctx, req.State.GetAttribute, &resp.Diagnostics)
	if values := g.read(ctx, key, &resp.Diagnostics); values != nil {
		g.store(ctx, &resp.State, values, &resp.Diagnostics)
	}
}

func (g *globalSettings) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// A singleton's settings always exist on the switch; forgetting them
	// is all there is to do. A keyed one goes back to its defaults.
	if g.key == nil {
		return
	}
	key := g.keyOf(ctx, req.State.GetAttribute, &resp.Diagnostics)
	cur := g.read(ctx, key, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var cmds []string
	for _, f := range g.fieldsFor(key) {
		switch v := cur[f.name].(type) {
		case types.Bool:
			if f.kind == flagField && v.ValueBool() {
				cmds = append(cmds, "no "+f.line)
			} else if f.kind == defaultOnField && !v.ValueBool() {
				cmds = append(cmds, f.line)
			}
		case types.String:
			if v.ValueString() != f.def {
				cmds = append(cmds, "no "+f.line)
			}
		case types.Int64:
			if v.ValueInt64() != f.defInt() {
				cmds = append(cmds, "no "+f.line)
			}
		case types.Set:
			var vals []string
			resp.Diagnostics.Append(v.ElementsAs(ctx, &vals, false)...)
			sort.Strings(vals)
			for _, e := range vals {
				cmds = append(cmds, "no "+f.line+" "+e)
			}
		}
	}
	if err := g.client.Configure(ctx, nil, cmds); err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("Cannot reset %s %d", g.typeName, key), err.Error())
	}
}

func (g *globalSettings) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if g.key != nil {
		id, err := strconv.ParseInt(req.ID, 10, 64)
		if err != nil || id < g.key.min || id > g.key.max {
			resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Expected a number, %d-%d.", g.key.min, g.key.max))
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(g.key.name), id)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), g.typeName)...)
}

// ------------------------------------------------------------ the resources

func newTimeResource() resource.Resource {
	return &globalSettings{
		typeName:    "time",
		description: "Time synchronisation and time zone.",
		fields: []settingField{
			{name: "ntp_enabled", kind: flagField, line: "ntp client", description: "Synchronise the clock with the NTP servers"},
			{name: "ntp_servers", kind: listField, line: "ntp server", oneWord: true,
				description: "NTP servers, by IP address or host name. Host names need fs3900_dns to be set up"},
			{name: "sntp_servers", kind: listField, line: "sntp server", oneWord: true, description: "SNTP servers"},
			{name: "timezone", kind: valueField, line: "clock timezone-predefined", oneWord: true,
				description: "One of the switch's predefined time zones, in the form `GMT+hhmm-City,City`; " +
					"`clock timezone-predefined ?` on the switch lists them. A custom `clock timezone` is not modelled"},
		},
	}
}

func newDNSResource() resource.Resource {
	return &globalSettings{
		typeName:    "dns",
		description: "The switch's own DNS client.",
		fields: []settingField{
			{name: "lookup", kind: flagField, line: "dns domain-lookup", description: "Resolve host names"},
			{name: "servers", kind: listField, line: "dns server", oneWord: true, description: "Name servers, by IP address"},
			{name: "domain", kind: valueField, line: "dns domain", oneWord: true, description: "Default domain name"},
		},
	}
}

func newSystemResource() resource.Resource {
	return &globalSettings{
		typeName:    "system",
		description: "System identity and switch-wide basics.",
		fields: []settingField{
			{name: "hostname", kind: valueField, line: "hostname", oneWord: true,
				description: "Name shown in the CLI prompt, to which the switch appends the unit number (`core` gives `core-1#`). " +
					"\"\" is the default, `Switch`. Scripts that wait for the old prompt will need updating"},
			{name: "location", kind: valueField, line: "snmp-server system-location", description: "System location"},
			{name: "contact", kind: valueField, line: "snmp-server system-contact", description: "System contact"},
			{name: "lldp_system_name", kind: valueField, line: "lldp system-name", oneWord: true, description: "System name announced over LLDP"},
			{name: "jumbo_frame", kind: flagField, line: "jumbo frame", description: "Jumbo frame support"},
		},
	}
}

func newLoggingResource() resource.Resource {
	return &globalSettings{
		typeName:    "logging",
		description: "System logging and remote syslog servers.",
		fields: []settingField{
			{name: "enabled", kind: defaultOnField, line: "logging on", description: "Log events at all"},
			{name: "servers", kind: listField, line: "logging server address", oneWord: true, stripSuffix: " port 514",
				description: "Remote syslog servers by IP address, on UDP port 514"},
		},
	}
}

func newServicesResource() resource.Resource {
	return &globalSettings{
		typeName:    "services",
		description: "Which management services the switch runs.",
		fields: []settingField{
			{name: "ssh", kind: flagField, line: "ip ssh server enable", description: "SSH server",
				refuseOff: "This provider reaches the switch over SSH; turning the SSH server off would cut it, and you, off. " +
					"Do that from the console if it is really wanted."},
			{name: "telnet", kind: defaultOnField, line: "service telnet enable", description: "Telnet server"},
			{name: "http", kind: defaultOnField, line: "service http enable", description: "Web UI over HTTP"},
			{name: "https", kind: defaultOnField, line: "service https enable", description: "Web UI over HTTPS"},
			{name: "snmp", kind: defaultOnField, line: "snmp-server enable", description: "SNMP agent, all versions; its communities and users stay configured while it is off"},
		},
	}
}

func newSpanningTreeResource() resource.Resource {
	return &globalSettings{
		typeName:    "spanning_tree",
		description: "Bridge-wide spanning tree settings. Per-port settings are on fs3900_interface.",
		fields: []settingField{
			{name: "enabled", kind: defaultOnField, line: "spanning-tree enable",
				description: "Run spanning tree at all. Turning it off or on restarts the protocol and interrupts forwarding"},
			{name: "mode", kind: valueField, line: "spanning-tree mode", def: "rstp", oneOf: []string{"stp", "rstp", "mstp"},
				description: "Protocol version. Changing it restarts spanning tree; ports can block for up to twice the forward time"},
			{name: "priority", kind: intField, line: "spanning-tree priority", def: "32768", min: 0, max: 61440,
				description: "Bridge priority, a multiple of 4096; the lowest in the network becomes root"},
			{name: "hello_time", kind: intField, line: "spanning-tree hello-time", def: "2", min: 1, max: 10,
				description: "Seconds between BPDUs"},
			{name: "max_age", kind: intField, line: "spanning-tree max-age", def: "20", min: 6, max: 40,
				description: "Seconds before a lost root is given up"},
			{name: "forward_time", kind: intField, line: "spanning-tree forward-time", def: "15", min: 4, max: 30,
				description: "Seconds spent in each of the listening and learning states"},
		},
	}
}

func newLoopbackDetectionResource() resource.Resource {
	return &globalSettings{
		typeName:    "loopback_detection",
		description: "Switch-wide loopback detection. Ports take part when `loopback_detection` is set on their fs3900_interface.",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "loopback-detect enable", description: "Loopback detection"},
			{name: "packet_interval", kind: intField, line: "loopback-detect packet-interval", def: "10", min: 1, max: 86400,
				description: "Seconds between detection packets"},
			{name: "recovery_interval", kind: intField, line: "loopback-detect recovery-interval", def: "60", min: 1, max: 86400,
				description: "Seconds before a port shut down by detection is brought back"},
		},
	}
}

func newLLDPResource() resource.Resource {
	return &globalSettings{
		typeName:    "lldp",
		description: "Switch-wide LLDP timers. The advertised system name is on fs3900_system, per-port LLDP on fs3900_interface.",
		fields: []settingField{
			{name: "tx_interval", kind: intField, line: "lldp timer msg-tx-interval", def: "30", min: 5, max: 32768,
				description: "Seconds between advertisements"},
			{name: "tx_hold", kind: intField, line: "lldp msg-tx-hold", def: "4", min: 2, max: 10,
				description: "Multiplier of the interval that neighbours keep the information for"},
			{name: "reinit_delay", kind: intField, line: "lldp timer reinit-delay", def: "2", min: 1, max: 10,
				description: "Seconds before LLDP restarts on a port"},
			{name: "tx_delay", kind: intField, line: "lldp timer tx-delay", def: "2", min: 1, max: 8192,
				description: "Least seconds between advertisements caused by a change"},
			{name: "notification_interval", kind: intField, line: "lldp notification-interval", def: "5", min: 5, max: 3600,
				description: "Least seconds between SNMP notifications"},
		},
	}
}

func newIGMPSnoopingResource() resource.Resource {
	return &globalSettings{
		typeName:    "igmp_snooping",
		description: "IGMP snooping. With it on, the switch stops flooding multicast it has seen no listener for.",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "ip igmp snooping", description: "IGMP snooping"},
			{name: "version", kind: intField, line: "ip igmp snooping version", def: "2", min: 1, max: 3, description: "IGMP version"},
			{name: "querier", kind: defaultOnField, line: "ip igmp snooping querier", description: "Act as IGMP querier; on by default"},
			{name: "discard_unknown", kind: defaultOnField, line: "ip igmp snooping discard-unknown", description: "Drop multicast for groups nobody joined instead of flooding it; on by default"},
			{name: "proxy_reporting", kind: flagField, line: "ip igmp snooping proxy-reporting", description: "Proxy reporting"},
			{name: "router_alert_check", kind: flagField, line: "ip igmp snooping router-alert-option-check", description: "Require the router alert option in IGMP messages"},
			{name: "tcn_flood", kind: flagField, line: "ip igmp snooping tcn-flood", description: "Flood multicast after a spanning tree topology change"},
			{name: "tcn_query_solicit", kind: flagField, line: "ip igmp snooping tcn-query-solicit", description: "Solicit a general query after a topology change"},
			{name: "version_exclusive", kind: flagField, line: "ip igmp snooping version-exclusive", description: "Discard IGMP messages of another version"},
			{name: "mrouter_aging_interval", kind: intField, line: "ip igmp snooping mrouter-aging-interval", def: "300", min: 1, max: 65535, description: "Seconds before a learned multicast router port expires"},
			{name: "unsolicited_report_interval", kind: intField, line: "ip igmp snooping unsolicited-report-interval", def: "400", min: 1, max: 65535, description: "Seconds between unsolicited reports when proxy reporting"},
			{name: "vlans", kind: listField, line: "ip igmp snooping vlan", oneWord: true,
				description: "VLAN ids snooping is switched on for"},
		},
	}
}

func newDHCPSnoopingResource() resource.Resource {
	return &globalSettings{
		typeName: "dhcp_snooping",
		description: "DHCP snooping. It acts in the VLANs listed in `vlans`; server replies are only accepted on ports with " +
			"`dhcp_snooping_trust` set on their fs3900_interface, so mark the uplinks trusted first.",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "dhcp snooping", description: "DHCP snooping"},
			{name: "vlans", kind: listField, line: "dhcp snooping vlan", oneWord: true, merged: true,
				description: "VLAN ids snooping acts in"},
		},
	}
}

func newIGMPSnoopingVLANResource() resource.Resource {
	const p = "ip igmp snooping vlan %d "
	return &globalSettings{
		typeName:   "igmp_snooping_vlan",
		configOnly: true,
		description: "IGMP snooping options of one VLAN. Whether snooping runs in the VLAN at all is " +
			"`vlans` of fs3900_igmp_snooping, and removing a VLAN there leaves these options in place.",
		key: &settingKey{name: "vlan_id", description: "VLAN id", min: 1, max: 4094},
		fields: []settingField{
			{name: "fast_leave", kind: flagField, line: p + "fast-leave", description: "Drop a port from a group as soon as it sends a leave"},
			{name: "version", kind: intField, line: p + "version", def: "0", min: 0, max: 3, description: "IGMP version in this VLAN; 0 follows the switch-wide version"},
			{name: "version_exclusive", kind: flagField, line: p + "version-exclusive", description: "Discard IGMP messages of another version"},
			{name: "query_interval", kind: intField, line: p + "query-interval", def: "125", min: 2, max: 31744, description: "Seconds between general queries"},
			{name: "query_max_response_time", kind: intField, line: p + "query-max-response-time", def: "100", min: 10, max: 31740, description: "Maximum response time advertised in queries, in tenths of a second"},
			{name: "last_member_query_interval", kind: intField, line: p + "last-member-query-interval", def: "10", min: 1, max: 31744, description: "Interval between last-member queries, in tenths of a second"},
			{name: "last_member_query_count", kind: intField, line: p + "last-member-query-count", def: "2", min: 1, max: 255, description: "Number of last-member queries"},
			{name: "general_query_suppression", kind: flagField, line: p + "general-query-suppression", description: "Send general queries only to multicast router ports"},
			{name: "mrd", kind: flagField, line: p + "mrd", description: "Multicast router discovery"},
			{name: "proxy_address", kind: valueField, line: p + "proxy-address", oneWord: true, description: "Source address of queries and proxied reports"},
			{name: "proxy_reporting", kind: valueField, line: p + "proxy-reporting", oneOf: []string{"enable", "disable"}, description: "Proxy reporting in this VLAN, overriding the switch-wide setting"},
			{name: "mrouter_ports", kind: listField, line: p + "mrouter interface", description: "Static multicast router ports, each as `ethernet 1/N` or `port-channel N`; a port must be a member of the VLAN"},
			{name: "static_groups", kind: listField, line: p + "static-group", description: "Static group memberships, each as `<group address> interface ethernet 1/N`"},
		},
	}
}

func newMLDSnoopingResource() resource.Resource {
	const p = "ipv6 mld snooping "
	return &globalSettings{
		typeName:    "mld_snooping",
		configOnly:  true,
		description: "MLD snooping (IPv6 multicast), switch-wide. Unlike IGMP snooping it has no per-VLAN switch: on is on in every VLAN.",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "ipv6 mld snooping", description: "MLD snooping"},
			{name: "version", kind: intField, line: p + "version", def: "2", min: 1, max: 2, description: "MLD version"},
			{name: "querier", kind: flagField, line: p + "querier", description: "Act as MLD querier"},
			{name: "query_interval", kind: intField, line: p + "query-interval", def: "125", min: 60, max: 125, description: "Seconds between general queries"},
			{name: "query_max_response_time", kind: intField, line: p + "query-max-response-time", def: "10", min: 5, max: 25, description: "Maximum response time advertised in queries, in seconds"},
			{name: "robustness", kind: intField, line: p + "robustness-variable", def: "2", min: 2, max: 10, description: "Robustness variable"},
			{name: "mrouter_aging_interval", kind: intField, line: p + "mrouter-aging-interval", def: "300", min: 300, max: 500, description: "Seconds before a learned multicast router port expires"},
			{name: "unknown_multicast", kind: valueField, line: p + "unknown-multicast mode", def: "to-router-port", oneOf: []string{"to-router-port", "flood"},
				description: "What happens to multicast for groups nobody joined"},
		},
	}
}

func newMLDSnoopingVLANResource() resource.Resource {
	const p = "ipv6 mld snooping vlan %d "
	return &globalSettings{
		typeName:    "mld_snooping_vlan",
		configOnly:  true,
		description: "MLD snooping options of one VLAN.",
		key:         &settingKey{name: "vlan_id", description: "VLAN id", min: 1, max: 4094},
		fields: []settingField{
			{name: "fast_leave", kind: flagField, line: p + "fast-leave", description: "Drop a port from a group as soon as it sends a done message"},
			{name: "mrouter_ports", kind: listField, line: p + "mrouter interface", description: "Static multicast router ports, each as `ethernet 1/N` or `port-channel N`"},
			{name: "static_groups", kind: listField, line: p + "static-group", description: "Static group memberships, each as `<group address> interface ethernet 1/N`, the address as the switch prints it (lower case, shortened)"},
		},
	}
}

var voiceOUIRE = regexp.MustCompile(`^[0-9A-F]{2}(-[0-9A-F]{2}){5} [0-9A-F]{2}(-[0-9A-F]{2}){5}$`)

func newVoiceVLANResource() resource.Resource {
	return &globalSettings{
		typeName:   "voice_vlan",
		configOnly: true,
		description: "The voice VLAN: which VLAN it is and how phones are recognised. Ports take part through the " +
			"`voice_vlan_*` arguments of fs3900_interface.",
		fields: []settingField{
			{name: "vlan_id", kind: valueField, line: "voice vlan", oneWord: true, pattern: regexp.MustCompile(`^[0-9]{1,4}$`), patternMsg: "must be a VLAN id",
				description: "The voice VLAN's id, as a string; the VLAN must exist"},
			{name: "aging", kind: intField, line: "voice vlan aging", def: "1440", min: 5, max: 43200, description: "Minutes a port stays in the voice VLAN after its phone was last seen"},
			{name: "ouis", kind: listField, line: "voice vlan mac-address", stripAfter: " description ", pattern: voiceOUIRE,
				patternMsg:  "must be an address and a mask as the switch prints them, e.g. `00-11-22-00-00-00 FF-FF-FF-00-00-00`",
				description: "Phone address ranges, each as `<address> <mask>` in upper case with dashes. Descriptions are not managed"},
		},
	}
}

func newARPInspectionResource() resource.Resource {
	return &globalSettings{
		typeName:   "arp_inspection",
		configOnly: true,
		description: "Dynamic ARP inspection: ARP packets on untrusted ports of the listed VLANs are checked against DHCP snooping. " +
			"Ports are trusted or rate-limited through `arp_inspection_*` of fs3900_interface. ",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "ip arp inspection", description: "ARP inspection"},
			{name: "vlans", kind: listField, line: "ip arp inspection vlan", oneWord: true, merged: true, description: "VLAN ids ARP inspection acts in"},
			{name: "validate", kind: wordsField, line: "ip arp inspection validate", oneOf: []string{"dst-mac", "ip", "src-mac"}, description: "Extra checks on each ARP packet"},
			{name: "filters", kind: listField, line: "ip arp inspection filter", removeStrip: " static",
				pattern: regexp.MustCompile(`^\S+ vlan \d+( static)?$`), patternMsg: "must look like `NAME vlan 100` or `NAME vlan 100 static`",
				description: "ARP access lists (fs3900_acl of type `arp`) applied to a VLAN, each as `<list> vlan <id>`, with ` static` appended to judge by the list alone. " +
					"The VLAN must exist; deleting a list drops its entries here"},
			{name: "log_buffer_logs", kind: intField, line: "ip arp inspection log-buffer logs", template: "ip arp inspection log-buffer logs %d interval %d", slot: 0,
				def: "20", min: 0, max: 256, description: "Log messages generated per interval; 0 for none"},
			{name: "log_buffer_interval", kind: intField, line: "ip arp inspection log-buffer logs", template: "ip arp inspection log-buffer logs %d interval %d", slot: 1,
				def: "10", min: 0, max: 86400, description: "Seconds of that interval"},
		},
	}
}

func newDoSProtectionResource() resource.Resource {
	return &globalSettings{
		typeName:    "dos_protection",
		configOnly:  true,
		description: "DoS protection: drops four kinds of malformed or scanning packets, switch-wide. All off by default.",
		fields: []settingField{
			{name: "land", kind: flagField, line: "dos-protection land", description: "Drop LAND attack packets (source equal to destination)"},
			{name: "tcp_null_scan", kind: flagField, line: "dos-protection tcp-null-scan", description: "Drop TCP null scan packets (no flags)"},
			{name: "tcp_syn_fin_scan", kind: flagField, line: "dos-protection tcp-syn-fin-scan", description: "Drop TCP packets with SYN and FIN set"},
			{name: "tcp_xmas_scan", kind: flagField, line: "dos-protection tcp-xmas-scan", description: "Drop TCP Xmas scan packets"},
		},
	}
}

func newCPUGuardResource() resource.Resource {
	return &globalSettings{
		typeName:   "cpu_guard",
		configOnly: true,
		description: "CPU guard: limits the packets handed to the switch's CPU while its utilization is high. " +
			"Each upper value must stay above its lower one; the switch refuses a change that crosses.",
		fields: []settingField{
			{name: "enabled", kind: flagField, line: "cpu guard", description: "CPU guard"},
			{name: "high_watermark", kind: intField, line: "cpu guard high-watermark", def: "90", min: 20, max: 100, above: "low_watermark", description: "CPU utilization in percent at which the guard starts limiting"},
			{name: "low_watermark", kind: intField, line: "cpu guard low-watermark", def: "70", min: 20, max: 100, description: "CPU utilization in percent at which it stops"},
			{name: "max_threshold", kind: intField, line: "cpu guard max-threshold", def: "500", min: 50, max: 500, above: "min_threshold", description: "Packets per second to the CPU, upper threshold"},
			{name: "min_threshold", kind: intField, line: "cpu guard min-threshold", def: "50", min: 50, max: 500, description: "Packets per second to the CPU, lower threshold"},
			{name: "trap", kind: flagField, line: "cpu guard trap", description: "Send an SNMP trap when the guard acts"},
		},
	}
}

func newUtilizationAlarmResource() resource.Resource {
	return &globalSettings{
		typeName:   "utilization_alarm",
		configOnly: true,
		description: "Thresholds, in percent, at which the switch raises and clears its CPU and memory utilization alarms. " +
			"A rising threshold must stay above its falling one.",
		fields: []settingField{
			{name: "cpu_rising", kind: intField, line: "cpu rising", def: "90", min: 1, max: 100, above: "cpu_falling", description: "CPU utilization that raises the alarm"},
			{name: "cpu_falling", kind: intField, line: "cpu falling", def: "70", min: 1, max: 100, description: "CPU utilization that clears it"},
			{name: "memory_rising", kind: intField, line: "memory rising", def: "90", min: 1, max: 100, above: "memory_falling", description: "Memory utilization that raises the alarm"},
			{name: "memory_falling", kind: intField, line: "memory falling", def: "70", min: 1, max: 100, description: "Memory utilization that clears it"},
		},
	}
}
