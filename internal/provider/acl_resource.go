package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var (
	_ resource.ResourceWithConfigure   = (*aclResource)(nil)
	_ resource.ResourceWithImportState = (*aclResource)(nil)
)

type aclResource struct{ client *cli.Client }

func newACLResource() resource.Resource { return &aclResource{} }

type aclModel struct {
	ID    types.String `tfsdk:"id"`
	Name  types.String `tfsdk:"name"`
	Type  types.String `tfsdk:"type"`
	Rules types.List   `tfsdk:"rules"`
}

// command is what creates or enters the list; header is how the switch
// prints it (`IP access-list ...`, with a capital IP).
func (m *aclModel) command() string {
	switch m.Type.ValueString() {
	case "extended":
		return "ip access-list extended " + m.Name.ValueString()
	case "mac":
		return "mac access-list " + m.Name.ValueString()
	case "arp":
		return "arp access-list " + m.Name.ValueString()
	}
	return "ip access-list " + m.Name.ValueString()
}

func (m *aclModel) header() string {
	c := m.command()
	if m.Type.ValueString() == "arp" {
		return c // printed in lower case, unlike the other two
	}
	proto, rest, _ := strings.Cut(c, " ")
	return strings.ToUpper(proto) + " " + rest
}

func (r *aclResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_acl"
}

func (r *aclResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "On the tested switch, access lists were created and bound to a port without link; no packet was seen filtered. " +
			"An IP access list and its rules, in order. Rules are given as the switch prints them " +
			"(for example the protocol of an extended rule in upper case: `permit TCP any host 192.0.2.1 destination-port 22`); " +
			"a rule the switch prints differently fails the apply with the printed form. " +
			"A change of rules empties the list and refills it in order. Binding a list to a port is not modelled. " +
			"A `mac` list matches on MAC addresses, e.g. `permit host 00-11-22-aa-bb-55 any` or `deny any any VID 100` " +
			"(the switch prints `VID` in capitals and addresses with dashes). " +
			"Import with `standard/NAME`, `extended/NAME`, `mac/NAME` or `arp/NAME`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Name of the list, one word. The switch prints the names of `arp` lists in lower case.",
				Validators:    []validator.String{stringvalidator.RegexMatches(oneWordRE, "must be a single word")},
				PlanModifiers: replace,
			},
			"type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("standard"),
				Description: "`standard` (IP, match on source address; the default), `extended` (IP), `mac`, or `arp` " +
					"(for `filters` of fs3900_arp_inspection; rules as printed, e.g. `permit ip host 192.0.2.1 any mac host 00-11-22-aa-bb-55 any`).",
				Validators:    []validator.String{stringvalidator.OneOf("standard", "extended", "mac", "arp")},
				PlanModifiers: replace,
			},
			"rules": schema.ListAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "`permit ...` and `deny ...` lines, first match wins.",
				Validators: []validator.List{
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(aclRuleRE, "must start with permit or deny, on one line with single spaces")),
				},
			},
		},
	}
}

func (r *aclResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// current returns the list's rules and whether the list exists.
func (r *aclResource) current(ctx context.Context, m *aclModel) ([]string, bool, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, false, err
	}
	// An empty list is only a line of its own; one with rules is a block.
	rules := rc.LinesIn(m.header())
	if rules == nil {
		rules = []string{}
	}
	return rules, hasLine(rc, m.header()) || len(rules) > 0, nil
}

// apply makes the list hold exactly the planned rules, in order, and stores
// what the switch then prints.
func (r *aclResource) apply(ctx context.Context, m *aclModel, have []string, diags *diag.Diagnostics) {
	var want []string
	diags.Append(m.Rules.ElementsAs(ctx, &want, false)...)
	if diags.HasError() {
		return
	}
	var cmds []string
	if !slices.Equal(have, want) {
		for _, rule := range have {
			cmds = append(cmds, "no "+rule)
		}
		cmds = append(cmds, want...)
	}
	var err error
	if len(cmds) == 0 {
		err = r.client.Configure(ctx, nil, []string{m.command()}) // create it, empty
	} else {
		err = r.client.Configure(ctx, []string{m.command()}, cmds)
	}
	if err != nil {
		diags.AddError("Cannot configure access list", err.Error())
	}
	got, _, rerr := r.current(ctx, m)
	if rerr != nil {
		diags.AddError("Cannot read running-config", rerr.Error())
		return
	}
	if err == nil && !slices.Equal(got, want) {
		diags.AddAttributeError(path.Root("rules"), "Rules read back differently",
			"The switch accepted the rules but prints them as:\n  "+strings.Join(got, "\n  ")+
				"\nWrite them that way. The list on the switch holds what is shown here.")
	}
	list, d := types.ListValueFrom(ctx, types.StringType, got)
	diags.Append(d...)
	m.Rules = list
	m.ID = types.StringValue(m.Type.ValueString() + "/" + m.Name.ValueString())
}

func (r *aclResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m aclModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, exists, err := r.current(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if exists {
		resp.Diagnostics.AddError("Access list already exists", fmt.Sprintf("`%s` is on the switch. Import it instead.", m.header()))
		return
	}
	r.apply(ctx, &m, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		// Do not leave a half-made list behind a failed create.
		_ = r.client.Configure(ctx, nil, []string{"no " + m.command()})
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *aclResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m aclModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rules, exists, err := r.current(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		return
	}
	list, d := types.ListValueFrom(ctx, types.StringType, rules)
	resp.Diagnostics.Append(d...)
	m.Rules = list
	m.ID = types.StringValue(m.Type.ValueString() + "/" + m.Name.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *aclResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m aclModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	have, _, err := r.current(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	r.apply(ctx, &m, have, &resp.Diagnostics)
	if !m.ID.IsUnknown() && !m.ID.IsNull() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *aclResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m aclModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no " + m.command()}); err != nil {
		resp.Diagnostics.AddError("Cannot delete access list", err.Error())
	}
}

func (r *aclResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	kind, name, ok := strings.Cut(req.ID, "/")
	if !ok || (kind != "standard" && kind != "extended" && kind != "mac" && kind != "arp") || !oneWordRE.MatchString(name) {
		resp.Diagnostics.AddError("Invalid import id", "Expected standard/NAME, extended/NAME, mac/NAME or arp/NAME.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("type"), kind)...)
}
