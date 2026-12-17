package provider

import (
	"context"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var _ resource.ResourceWithConfigure = (*saveConfigResource)(nil)

type saveConfigResource struct{ client *cli.Client }

func newSaveConfigResource() resource.Resource { return &saveConfigResource{} }

type saveConfigModel struct {
	Triggers  types.Map    `tfsdk:"triggers"`
	FileName  types.String `tfsdk:"file_name"`
	LastSaved types.String `tfsdk:"last_saved"`
}

func (r *saveConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_save_config"
}

func (r *saveConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Runs `copy running-config startup-config` when created and whenever `triggers` changes. " +
			"Without it, changes live only in the running-config and are lost on reboot. " +
			"Make it depend on the resources whose changes it should persist.",
		Attributes: map[string]schema.Attribute{
			"triggers": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Description: "Arbitrary values; any change saves the config again.",
			},
			"file_name": schema.StringAttribute{
				Optional: true,
				Description: "Config file on flash to write. Defaults to the file the switch currently boots from " +
					"(the one `dir` marks Active). Note that writing a new name also makes that file the startup config.",
			},
			"last_saved": schema.StringAttribute{
				Computed:    true,
				Description: "RFC 3339 time of the last save made by this resource.",
			},
		},
	}
}

func (r *saveConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *saveConfigResource) save(ctx context.Context, m *saveConfigModel) error {
	if err := r.client.SaveConfig(ctx, m.FileName.ValueString()); err != nil {
		return err
	}
	m.LastSaved = types.StringValue(time.Now().UTC().Format(time.RFC3339))
	return nil
}

func (r *saveConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m saveConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.save(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot save configuration", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *saveConfigResource) Read(context.Context, resource.ReadRequest, *resource.ReadResponse) {
	// Nothing to refresh: the resource records an action, not switch state.
}

func (r *saveConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m saveConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.save(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot save configuration", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *saveConfigResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}
