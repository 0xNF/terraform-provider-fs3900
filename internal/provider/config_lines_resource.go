package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var (
	_ resource.ResourceWithConfigure      = (*configLinesResource)(nil)
	_ resource.ResourceWithValidateConfig = (*configLinesResource)(nil)
)

// configLinesResource manages raw configuration lines in one context. It is
// the escape hatch for features without a typed resource.
type configLinesResource struct{ client *cli.Client }

func newConfigLinesResource() resource.Resource { return &configLinesResource{} }

type configLinesModel struct {
	ID      types.String `tfsdk:"id"`
	Context types.String `tfsdk:"context"`
	Lines   types.List   `tfsdk:"lines"`
	Undo    types.Map    `tfsdk:"undo"`
}

// One command on one line, already in the form the switch prints it.
var configLineRE = regexp.MustCompile(`^\S+( \S+)*$`)

func (r *configLinesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_config_lines"
}

func (r *configLinesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	line := []validator.String{
		stringvalidator.RegexMatches(configLineRE, "must be a single command without leading, trailing or repeated spaces"),
	}
	resp.Schema = schema.Schema{
		Description: "Raw configuration lines in one context of the switch configuration, for features that have no typed resource. " +
			"Each line must be written exactly as `show running-config` prints it, because that is how the provider recognises it: " +
			"a line that the switch stores in another form, or does not print because it is the default, is reported as an error after apply. " +
			"Lines are sent in order. A line dropped from the list, and every line on destroy, is undone with `no <line>` " +
			"(or the line without `no` if it starts with it) unless `undo` says otherwise. " +
			"Lines that exist before this resource is created are adopted, and removed on destroy like the others. " +
			"Do not manage settings here that a typed resource (fs3900_vlan, fs3900_interface) also manages.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"context": schema.StringAttribute{
				Optional: true,
				Description: "Where the lines live: omit for global configuration, or give the command that enters a block, " +
					"exactly as the running-config shows its header, e.g. `interface ethernet 1/5`, `interface vlan 100`, `line vty`.",
				Validators:    line,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"lines": schema.ListAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "The configuration lines, in the order they are to be sent.",
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(line...),
				},
			},
			"undo": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Description: "For lines whose removal is not `no <line>`: map from the line to the command that removes it, " +
					"e.g. `{ \"description uplink\" = \"no description\" }`. An empty string means the line is left in place when dropped.",
			},
		},
	}
}

func (r *configLinesResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *configLinesResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m configLinesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Lines.IsUnknown() {
		return
	}
	var lines []types.String
	resp.Diagnostics.Append(m.Lines.ElementsAs(ctx, &lines, false)...)
	for _, l := range lines {
		if l.IsUnknown() {
			continue
		}
		// These change which block later lines apply to, which would
		// silently put them somewhere else than `context` says.
		switch first, _, _ := strings.Cut(l.ValueString(), " "); {
		case first == "exit", first == "end", first == "interface", first == "configure",
			l.ValueString() == "vlan database", strings.HasPrefix(l.ValueString(), "line "):
			resp.Diagnostics.AddAttributeError(path.Root("lines"), "Line changes the configuration context",
				fmt.Sprintf("%q enters or leaves a configuration block. Put the block in `context` and only its settings in `lines`.", l.ValueString()))
		}
	}
}

func stringsOf(ctx context.Context, list types.List, diags *diag.Diagnostics) []string {
	var out []string
	if !list.IsNull() && !list.IsUnknown() {
		diags.Append(list.ElementsAs(ctx, &out, false)...)
	}
	return out
}

// undoFor returns the command that removes a line, or "" to leave it.
func undoFor(line string, overrides map[string]string) string {
	if cmd, ok := overrides[line]; ok {
		return cmd
	}
	if rest, ok := strings.CutPrefix(line, "no "); ok {
		return rest
	}
	return "no " + line
}

func (m *configLinesModel) contexts() []string {
	if c := m.Context.ValueString(); c != "" {
		return []string{c}
	}
	return nil
}

func (m *configLinesModel) where() string {
	if c := m.Context.ValueString(); c != "" {
		return "`" + c + "`"
	}
	return "the global configuration"
}

// present returns the set of lines the switch currently has in the context.
func (r *configLinesResource) present(ctx context.Context, m *configLinesModel) (map[string]bool, []string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	have := rc.LinesIn(m.Context.ValueString())
	set := make(map[string]bool, len(have))
	for _, l := range have {
		set[l] = true
	}
	return set, have, nil
}

// apply sends the undo commands for `remove` and then the lines of `want`
// that are missing, and verifies that every wanted line is printed back.
func (r *configLinesResource) apply(ctx context.Context, m *configLinesModel, want, remove []string, undo map[string]string, diags *diag.Diagnostics) {
	have, _, err := r.present(ctx, m)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	var cmds []string
	for _, l := range remove {
		if cmd := undoFor(l, undo); have[l] && cmd != "" {
			cmds = append(cmds, cmd)
		}
	}
	for _, l := range want {
		if !have[l] {
			cmds = append(cmds, l)
		}
	}
	if err := r.client.Configure(ctx, m.contexts(), cmds); err != nil {
		diags.AddError("Cannot apply configuration lines", err.Error())
		return
	}

	have, all, err := r.present(ctx, m)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	var missing []string
	for _, l := range want {
		if !have[l] {
			missing = append(missing, l)
		}
	}
	if len(missing) > 0 {
		diags.AddAttributeError(path.Root("lines"), "Lines not found in the running-config after apply",
			fmt.Sprintf("The switch accepted these commands but does not print them in %s:\n\n  %s\n\n"+
				"It may store them in another form, or omit them because they are the default. "+
				"Write each line the way the switch prints it. That context currently contains:\n\n  %s",
				m.where(), strings.Join(missing, "\n  "), strings.Join(all, "\n  ")))
	}
	var stuck []string
	for _, l := range remove {
		if have[l] && undoFor(l, undo) != "" {
			stuck = append(stuck, l)
		}
	}
	if len(stuck) > 0 {
		diags.AddError("Lines still present after removal",
			fmt.Sprintf("These lines are still in %s after their undo command ran:\n\n  %s\n\n"+
				"Give the right removal command for them in `undo`.", m.where(), strings.Join(stuck, "\n  ")))
	}
}

func (m *configLinesModel) undoMap(ctx context.Context, diags *diag.Diagnostics) map[string]string {
	out := map[string]string{}
	if !m.Undo.IsNull() && !m.Undo.IsUnknown() {
		diags.Append(m.Undo.ElementsAs(ctx, &out, false)...)
	}
	return out
}

func (r *configLinesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan configLinesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue("global")
	if c := plan.Context.ValueString(); c != "" {
		plan.ID = types.StringValue(c)
	}
	// Record the resource before applying: if a line fails halfway, the
	// ones already sent are in state and a later destroy removes them.
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	r.apply(ctx, &plan, stringsOf(ctx, plan.Lines, &resp.Diagnostics), nil, nil, &resp.Diagnostics)
}

func (r *configLinesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state configLinesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	have, _, err := r.present(ctx, &state)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	// Keep the configured order; drop what the switch no longer has, so
	// the next plan shows those lines as to be added again.
	var kept []string
	for _, l := range stringsOf(ctx, state.Lines, &resp.Diagnostics) {
		if have[l] {
			kept = append(kept, l)
		}
	}
	if len(kept) == 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	lines, d := types.ListValueFrom(ctx, types.StringType, kept)
	resp.Diagnostics.Append(d...)
	state.Lines = lines
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *configLinesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state configLinesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want := stringsOf(ctx, plan.Lines, &resp.Diagnostics)
	wanted := map[string]bool{}
	for _, l := range want {
		wanted[l] = true
	}
	var remove []string
	for _, l := range stringsOf(ctx, state.Lines, &resp.Diagnostics) {
		if !wanted[l] {
			remove = append(remove, l)
		}
	}
	// A dropped line is undone as the previous configuration said, unless
	// the new one still mentions it.
	undo := state.undoMap(ctx, &resp.Diagnostics)
	for l, cmd := range plan.undoMap(ctx, &resp.Diagnostics) {
		undo[l] = cmd
	}
	r.apply(ctx, &plan, want, remove, undo, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	// Partly applied: keep track of every old or new line that is on the
	// switch now, so none is orphaned.
	have, _, err := r.present(ctx, &plan)
	if err != nil {
		return
	}
	var kept []string
	for _, l := range append(stringsOf(ctx, state.Lines, &resp.Diagnostics), want...) {
		if have[l] {
			kept = append(kept, l)
			have[l] = false
		}
	}
	lines, d := types.ListValueFrom(ctx, types.StringType, kept)
	resp.Diagnostics.Append(d...)
	state.Lines = lines
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *configLinesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state configLinesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	remove := stringsOf(ctx, state.Lines, &resp.Diagnostics)
	// Undo in reverse order of application.
	for i, j := 0, len(remove)-1; i < j; i, j = i+1, j-1 {
		remove[i], remove[j] = remove[j], remove[i]
	}
	r.apply(ctx, &state, nil, remove, state.undoMap(ctx, &resp.Diagnostics), &resp.Diagnostics)
}
