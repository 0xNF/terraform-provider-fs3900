package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var (
	_ resource.ResourceWithConfigure   = (*vlanResource)(nil)
	_ resource.ResourceWithImportState = (*vlanResource)(nil)
)

type vlanResource struct{ client *cli.Client }

func newVLANResource() resource.Resource { return &vlanResource{} }

type vlanModel struct {
	ID     types.String `tfsdk:"id"`
	VLANID types.Int64  `tfsdk:"vlan_id"`
	Name   types.String `tfsdk:"name"`
}

func (r *vlanResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vlan"
}

func (r *vlanResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A VLAN in the switch's `vlan database`. Import with the VLAN id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"vlan_id": schema.Int64Attribute{
				Required:      true,
				Description:   "VLAN id, 2-4094. VLAN 1 always exists; import it rather than creating it.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "VLAN name: up to 32 characters, no whitespace. If unset, whatever the switch reports.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^[!-~]{1,32}$`), "must be 1-32 printable characters without spaces"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *vlanResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read fills m from the running-config; found is false if the VLAN is gone.
func (r *vlanResource) read(ctx context.Context, m *vlanModel) (found bool, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	id := int(m.VLANID.ValueInt64())
	v, ok := rc.VLANs[id]
	if !ok {
		return false, nil
	}
	m.ID = types.StringValue(strconv.Itoa(id))
	m.Name = types.StringValue(v.Name)
	return true, nil
}

func (r *vlanResource) apply(ctx context.Context, m *vlanModel) error {
	cmd := fmt.Sprintf("vlan %d", m.VLANID.ValueInt64())
	if !m.Name.IsNull() && !m.Name.IsUnknown() && m.Name.ValueString() != "" {
		cmd += " name " + m.Name.ValueString()
	}
	if err := r.client.Configure(ctx, []string{"vlan database"}, []string{cmd}); err != nil {
		return err
	}
	found, err := r.read(ctx, m)
	if err == nil && !found {
		err = fmt.Errorf("VLAN %d is missing from the running-config after %q", m.VLANID.ValueInt64(), cmd)
	}
	return err
}

func (r *vlanResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m vlanModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if _, exists := rc.VLANs[int(m.VLANID.ValueInt64())]; exists {
		resp.Diagnostics.AddError("VLAN already exists",
			fmt.Sprintf("VLAN %d is already on the switch. Import it: tofu import <address> %[1]d", m.VLANID.ValueInt64()))
		return
	}
	if err := r.apply(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot create VLAN", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *vlanResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m vlanModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := r.read(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *vlanResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m vlanModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.apply(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot update VLAN", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *vlanResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m vlanModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.VLANID.ValueInt64()
	if id == 1 {
		resp.Diagnostics.AddWarning("VLAN 1 left in place", "The default VLAN cannot be deleted; it was only removed from state.")
		return
	}
	// Deleting a VLAN that ports still use is not safe on this switch. It
	// sometimes refuses and sometimes complies, and a port whose untagged
	// VLAN was deleted this way could no longer be given an access VLAN.
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if users := rc.VLANUsers(int(id)); len(users) > 0 {
		resp.Diagnostics.AddError("VLAN is still in use",
			fmt.Sprintf("VLAN %d is still referenced by: %s. Move those interfaces to another VLAN first. "+
				"Destroying an fs3900_interface does not change the port, so set its VLANs explicitly and apply before destroying the VLAN.",
				id, strings.Join(users, ", ")))
		return
	}
	if err := r.client.Configure(ctx, []string{"vlan database"}, []string{fmt.Sprintf("no vlan %d", id)}); err != nil {
		resp.Diagnostics.AddError("Cannot delete VLAN", err.Error())
	}
}

func (r *vlanResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.Atoi(req.ID)
	if err != nil || id < 1 || id > 4094 {
		resp.Diagnostics.AddError("Invalid import id", "Expected a VLAN id between 1 and 4094.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vlan_id"), int64(id))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
