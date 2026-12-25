package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var _ resource.ResourceWithConfigure = (*snmpCommunityResource)(nil)

type snmpCommunityResource struct{ client *cli.Client }

func newSNMPCommunityResource() resource.Resource { return &snmpCommunityResource{} }

type snmpCommunityModel struct {
	Community types.String `tfsdk:"community"`
	Access    types.String `tfsdk:"access"`
}

func (r *snmpCommunityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_community"
}

func (r *snmpCommunityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An SNMP v1/v2c community string. The switch stores and prints community strings in clear text. " +
			"Communities that are not declared go unnoticed; `fs3900_snmp_communities` manages the full set instead.",
		Attributes: map[string]schema.Attribute{
			"community": schema.StringAttribute{
				Required:      true,
				Sensitive:     true,
				Description:   "The community string, a single word.",
				Validators:    []validator.String{communityRE},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"access": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("ro"),
				Description: "`ro` (read-only, the default) or `rw` (read/write).",
				Validators:  []validator.String{stringvalidator.OneOf("ro", "rw")},
			},
		},
	}
}

func (r *snmpCommunityResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

const communityPrefix = "snmp-server community"

// access returns the access level the switch has for the community, or ""
// if the community does not exist.
func (r *snmpCommunityResource) access(ctx context.Context, community string) (string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", err
	}
	for _, v := range valuesOf(rc, communityPrefix) {
		if name, access, _ := strings.Cut(v, " "); name == community {
			if access == "" {
				access = "ro"
			}
			return access, nil
		}
	}
	return "", nil
}

func (r *snmpCommunityResource) set(ctx context.Context, m *snmpCommunityModel) error {
	// The library redacts the community in its errors and logs; never put
	// it in a message of our own.
	cmd := fmt.Sprintf("%s %s %s", communityPrefix, m.Community.ValueString(), m.Access.ValueString())
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		return err
	}
	got, err := r.access(ctx, m.Community.ValueString())
	if err != nil {
		return err
	}
	if got != m.Access.ValueString() {
		return fmt.Errorf("the switch reports access %q for the community after setting %q", got, m.Access.ValueString())
	}
	return nil
}

func (r *snmpCommunityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m snmpCommunityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot create SNMP community", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpCommunityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpCommunityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	access, err := r.access(ctx, m.Community.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if access == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.Access = types.StringValue(access)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpCommunityResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m snmpCommunityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot update SNMP community", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpCommunityResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m snmpCommunityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cmd := fmt.Sprintf("no %s %s", communityPrefix, m.Community.ValueString())
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		resp.Diagnostics.AddError("Cannot delete SNMP community", err.Error())
	}
}
