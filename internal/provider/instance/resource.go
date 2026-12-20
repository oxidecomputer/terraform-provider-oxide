// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package instance

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/objectvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/oxidecomputer/oxide.go/oxide"

	"github.com/oxidecomputer/terraform-provider-oxide/internal/provider/shared"
	oxidevalidator "github.com/oxidecomputer/terraform-provider-oxide/internal/provider/validator"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                 = (*Resource)(nil)
	_ resource.ResourceWithConfigure    = (*Resource)(nil)
	_ resource.ResourceWithUpgradeState = (*Resource)(nil)
)

// NewResource is a helper function to simplify the provider implementation.
func NewResource() resource.Resource {
	return &Resource{}
}

// Resource is the resource implementation.
type Resource struct {
	client *oxide.Client
}

type ResourceModel struct {
	AntiAffinityGroups        types.Set                `tfsdk:"anti_affinity_groups"`
	AutoRestartPolicy         types.String             `tfsdk:"auto_restart_policy"`
	BootDiskID                types.String             `tfsdk:"boot_disk_id"`
	CPUPlatform               types.String             `tfsdk:"cpu_platform"`
	VirtualPlatform           types.String             `tfsdk:"virtual_platform"`
	Description               types.String             `tfsdk:"description"`
	DiskAttachments           types.Set                `tfsdk:"disk_attachments"`
	EnableJumboFrames         types.Bool               `tfsdk:"enable_jumbo_frames"`
	ExternalIPs               *ExternalIPResourceModel `tfsdk:"external_ips"`
	AttachedExternalIPs       types.Object             `tfsdk:"attached_external_ips"`
	Hostname                  types.String             `tfsdk:"hostname"`
	ID                        types.String             `tfsdk:"id"`
	Memory                    types.Int64              `tfsdk:"memory"`
	Name                      types.String             `tfsdk:"name"`
	NetworkInterfaces         []NICResourceModel       `tfsdk:"network_interfaces"`
	AttachedNetworkInterfaces types.Map                `tfsdk:"attached_network_interfaces"`
	NCPUs                     types.Int64              `tfsdk:"ncpus"`
	ProjectID                 types.String             `tfsdk:"project_id"`
	SSHPublicKeys             types.Set                `tfsdk:"ssh_public_keys"`
	StartOnCreate             types.Bool               `tfsdk:"start_on_create"`
	StopTimeout               types.Int64              `tfsdk:"stop_timeout_seconds"`
	TimeCreated               types.String             `tfsdk:"time_created"`
	TimeModified              types.String             `tfsdk:"time_modified"`
	Timeouts                  timeouts.Value           `tfsdk:"timeouts"`
	UserData                  types.String             `tfsdk:"user_data"`

	ForceStop *ForceStop `tfsdk:"force_stop"`
}

type NICResourceModel struct {
	Name        types.String          `tfsdk:"name"`
	Description types.String          `tfsdk:"description"`
	SubnetID    types.String          `tfsdk:"subnet_id"`
	VPCID       types.String          `tfsdk:"vpc_id"`
	IPConfig    IPConfigResourceModel `tfsdk:"ip_config"`
}

func (nic NICResourceModel) Hash() string {
	h := md5.New()

	// Hash user-provided values to detect changes to the configuration.
	io.WriteString(h, nic.Name.ValueString())
	io.WriteString(h, nic.Description.ValueString())
	io.WriteString(h, nic.SubnetID.ValueString())
	io.WriteString(h, nic.VPCID.ValueString())
	if nic.IPConfig.V4 != nil {
		io.WriteString(h, nic.IPConfig.V4.IP.ValueString())
	}
	if nic.IPConfig.V6 != nil {
		io.WriteString(h, nic.IPConfig.V6.IP.ValueString())
	}

	return string(h.Sum(nil))
}

type IPConfigResourceModel struct {
	V4 *IPConfigV4ResourceModel `tfsdk:"v4"`
	V6 *IPConfigV6ResourceModel `tfsdk:"v6"`
}

type IPConfigV4ResourceModel struct {
	IP types.String `tfsdk:"ip"`
}

type IPConfigV6ResourceModel struct {
	IP types.String `tfsdk:"ip"`
}

type AttachedNICResourceModel struct {
	ID           types.String         `tfsdk:"id"`
	Name         types.String         `tfsdk:"name"`
	Description  types.String         `tfsdk:"description"`
	SubnetID     types.String         `tfsdk:"subnet_id"`
	VPCID        types.String         `tfsdk:"vpc_id"`
	InstanceID   types.String         `tfsdk:"instance_id"`
	Primary      types.Bool           `tfsdk:"primary"`
	MAC          types.String         `tfsdk:"mac_address"`
	IPStack      IPStackResourceModel `tfsdk:"ip_stack"`
	TimeCreated  types.String         `tfsdk:"time_created"`
	TimeModified types.String         `tfsdk:"time_modified"`
}

type IPStackResourceModel struct {
	V4 *IPStackV4ResourceModel `tfsdk:"v4"`
	V6 *IPStackV6ResourceModel `tfsdk:"v6"`
}

type IPStackV4ResourceModel struct {
	IP types.String `tfsdk:"ip"`
}

type IPStackV6ResourceModel struct {
	IP types.String `tfsdk:"ip"`
}

type ExternalIPResourceModel struct {
	Ephemeral []EphemeralIPResourceModel `tfsdk:"ephemeral"`
	Floating  []FloatingIPResourceModel  `tfsdk:"floating"`
}

func (ip *ExternalIPResourceModel) Empty() bool {
	return ip == nil || len(ip.Ephemeral) == 0 && len(ip.Floating) == 0
}

type EphemeralIPResourceModel struct {
	PoolID    types.String `tfsdk:"pool_id"`
	IPVersion types.String `tfsdk:"ip_version"`
}

type FloatingIPResourceModel struct {
	ID types.String `tfsdk:"id"`
}

type AttachedExternalIPsModel struct {
	Ephemeral []AttachedEphemeralIPModel `tfsdk:"ephemeral"`
	Floating  []AttachedFloatingIPModel  `tfsdk:"floating"`
	SNAT      []AttachedSNATIPModel      `tfsdk:"snat"`
}

type AttachedEphemeralIPModel struct {
	IP        types.String `tfsdk:"ip"`
	IPPoolID  types.String `tfsdk:"ip_pool_id"`
	IPVersion types.String `tfsdk:"ip_version"`
}

type AttachedFloatingIPModel struct {
	IP       types.String `tfsdk:"ip"`
	ID       types.String `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	IPPoolID types.String `tfsdk:"ip_pool_id"`
}

type AttachedSNATIPModel struct {
	IP        types.String `tfsdk:"ip"`
	IPPoolID  types.String `tfsdk:"ip_pool_id"`
	FirstPort types.Int64  `tfsdk:"first_port"`
	LastPort  types.Int64  `tfsdk:"last_port"`
}

type ForceStop struct {
	Update  types.Bool `tfsdk:"update"`
	Destroy types.Bool `tfsdk:"destroy"`
}

var AttachedNICType = types.ObjectType{}.WithAttributeTypes(
	map[string]attr.Type{
		"id":          types.StringType,
		"name":        types.StringType,
		"description": types.StringType,
		"subnet_id":   types.StringType,
		"vpc_id":      types.StringType,
		"instance_id": types.StringType,
		"primary":     types.BoolType,
		"mac_address": types.StringType,
		"ip_stack": types.ObjectType{
			AttrTypes: map[string]attr.Type{
				"v4": types.ObjectType{
					AttrTypes: map[string]attr.Type{
						"ip": types.StringType,
					},
				},
				"v6": types.ObjectType{
					AttrTypes: map[string]attr.Type{
						"ip": types.StringType,
					},
				},
			},
		},
		"time_created":  types.StringType,
		"time_modified": types.StringType,
	},
)

var AttachedEphemeralIPType = types.ObjectType{}.WithAttributeTypes(
	map[string]attr.Type{
		"ip":         types.StringType,
		"ip_pool_id": types.StringType,
		"ip_version": types.StringType,
	},
)

var AttachedFloatingIPType = types.ObjectType{}.WithAttributeTypes(
	map[string]attr.Type{
		"ip":         types.StringType,
		"id":         types.StringType,
		"name":       types.StringType,
		"ip_pool_id": types.StringType,
	},
)

var AttachedSNATIPType = types.ObjectType{}.WithAttributeTypes(
	map[string]attr.Type{
		"ip":         types.StringType,
		"ip_pool_id": types.StringType,
		"first_port": types.Int64Type,
		"last_port":  types.Int64Type,
	},
)

var AttachedExternalIPsType = types.ObjectType{}.WithAttributeTypes(
	map[string]attr.Type{
		"ephemeral": types.ListType{ElemType: AttachedEphemeralIPType},
		"floating":  types.ListType{ElemType: AttachedFloatingIPType},
		"snat":      types.ListType{ElemType: AttachedSNATIPType},
	},
)

// Metadata returns the resource type name.
func (r *Resource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = "oxide_instance"
}

// Configure adds the provider configured client to the data source.
func (r *Resource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	_ *resource.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}

	r.client = req.ProviderData.(*oxide.Client)
}

// ImportState imports an existing instance resource into Terraform state.
func (r *Resource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// Schema defines the schema for the resource.
func (r *Resource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		Version: 2,
		MarkdownDescription: shared.ReplaceBackticks(`
This resource manages instances.

!> Updates will stop and start the instance.

-> When setting a boot disk using ''boot_disk_id'', the boot disk ID must also be present in ''disk_attachments''.
`),
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{
				Required:    true,
				Description: "ID for the project containing this instance.",
				Validators: []validator.String{
					oxidevalidator.IsUUID(),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name of the instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"description": schema.StringAttribute{
				Required:    true,
				Description: "Human-readable free-form text about the instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"hostname": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "RFC1035-compliant hostname for the instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIf(
						ModifyPlanForHostnameDeprecation, "", "",
					),
				},
			},
			"memory": schema.Int64Attribute{
				Required:    true,
				Description: "The amount of RAM (in bytes) to be allocated to the instance.",
			},
			"ncpus": schema.Int64Attribute{
				Required:    true,
				Description: "The number of vCPUs to be allocated to the instance.",
				Validators: []validator.Int64{
					int64validator.AtLeast(1),
				},
			},
			"auto_restart_policy": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The auto-restart policy for this instance. This policy determines whether the instance should be automatically restarted by the control plane on failure. Must be one of `best_effort` or `never`.",
				Validators: []validator.String{
					stringvalidator.OneOf(
						string(oxide.InstanceAutoRestartPolicyBestEffort),
						string(oxide.InstanceAutoRestartPolicyNever),
					),
				},
			},
			"cpu_platform": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The CPU platform to be used for this instance. If unset, the instance requires no particular CPU platform and will use the most general CPU platform supported by the sled it is placed on. Refer to the Oxide API documentation for more details.",
			},
			"virtual_platform": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("generic_v0_latest"),
				MarkdownDescription: "An instance's virtual platform specifies guest software's perception of emulated hardware's identifiers, features, and in some cases, behavior. Refer to the Oxide API documentation for more details.",
			},
			"enable_jumbo_frames": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether to enable jumbo frames (8500 byte MTU) on the instance's primary network interface. Enabling this requires the fleet-wide jumbo-frames opt-in to be enabled. Changes only take effect on the next instance restart.",
			},
			"anti_affinity_groups": schema.SetAttribute{
				Optional:    true,
				Description: "IDs of the anti-affinity groups to which this instance should be added.",
				ElementType: types.StringType,
			},
			"boot_disk_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "ID of the disk the instance should be booted from. Specifying a boot disk is optional but recommended to ensure predictable boot behavior. When provided, this ID must also be present in `disk_attachments`.",
				Validators: []validator.String{
					oxidevalidator.IsUUID(),
					stringvalidator.AlsoRequires(
						path.MatchRoot("disk_attachments"),
					),
				},
			},
			"start_on_create": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether to start this instance upon creation.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.RequiresReplaceIfConfigured(),
				},
			},
			"stop_timeout_seconds": schema.Int64Attribute{
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(0),
				MarkdownDescription: "How long the guest is given to shut itself down before it is forcibly powered off. A timeout period of zero seconds results in no power button signal, instead stopping the instance immediately. Must be an integer value between 0 and 900 (inclusive).",
				Validators: []validator.Int64{
					int64validator.Between(0, 900),
				},
			},
			"disk_attachments": schema.SetAttribute{
				Optional:            true,
				MarkdownDescription: "IDs of the disks to be attached to the instance. The order of this list does not guarantee a boot order for the instance.",
				ElementType:         types.StringType,
			},
			"ssh_public_keys": schema.SetAttribute{
				Optional:    true,
				Description: "An allowlist of SSH public keys to be transferred to the instance via cloud-init during instance creation. If an empty list is provided, no public keys will be transmitted to the instance.",
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Set{
					setplanmodifier.RequiresReplace(),
				},
				Validators: []validator.Set{
					setvalidator.NoNullValues(),
					setvalidator.ValueStringsAre(
						stringvalidator.NoneOf(""),
					),
				},
			},
			// Changes to network_interfaces need to be tracked manually.
			// When adding a new attribute, check if they also need to be
			// added to NICResourceModel.Hash() and
			// instanceNetworkInterfacesPlanModifier.PlanModifySet().
			"network_interfaces": schema.SetNestedAttribute{
				Optional:    true,
				Description: "The network interfaces to be created for this instance.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Required:    true,
							Description: "Name of the instance network interface.",
							// TODO: Remove once update is implemented
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplaceIf(
									shared.RequiresReplaceUnlessEmptyStringOrNull(), "", "",
								),
							},
						},
						"description": schema.StringAttribute{
							Required:    true,
							Description: "Description for the instance network interface.",
							// TODO: Remove once update is implemented
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplaceIf(
									shared.RequiresReplaceUnlessEmptyStringOrNull(), "", "",
								),
							},
						},
						"subnet_id": schema.StringAttribute{
							Required:    true,
							Description: "ID of the VPC subnet in which to create the instance network interface.",
							Validators: []validator.String{
								oxidevalidator.IsUUID(),
							},
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplaceIf(
									shared.RequiresReplaceUnlessEmptyStringOrNull(), "", "",
								),
							},
						},
						"vpc_id": schema.StringAttribute{
							Required:    true,
							Description: "ID of the VPC in which to create the instance network interface.",
							Validators: []validator.String{
								oxidevalidator.IsUUID(),
							},
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplaceIf(
									shared.RequiresReplaceUnlessEmptyStringOrNull(), "", "",
								),
							},
						},
						"ip_config": schema.SingleNestedAttribute{
							Required:    true,
							Description: "The IP stack configuration for this interface.",
							Validators: []validator.Object{
								instanceIPConfigValidator{},
							},
							Attributes: map[string]schema.Attribute{
								"v4": schema.SingleNestedAttribute{
									Optional:    true,
									Description: "Configuration for the instance network interface's IPv4 addressing.",
									Attributes: map[string]schema.Attribute{
										"ip": schema.StringAttribute{
											Required: true,
											Validators: []validator.String{
												ipConfigValidator{oxide.IpVersionV4},
											},
											Description: `The IPv4 address for the instance network interface or "auto" to auto-assign one.`,
										},
									},
								},
								"v6": schema.SingleNestedAttribute{
									Optional:    true,
									Description: "Configuration for the instance network interface's IPv6 addressing.",
									Attributes: map[string]schema.Attribute{
										"ip": schema.StringAttribute{
											Required: true,
											Validators: []validator.String{
												ipConfigValidator{oxide.IpVersionV6},
											},
											Description: `The IPv6 address for the instance network interface or "auto" to auto-assign one.`,
										},
									},
								},
							},
						},
					},
				},
			},
			"attached_network_interfaces": schema.MapNestedAttribute{
				Computed:    true,
				Description: "Network interfaces attached to the instance.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Computed:    true,
							Description: "Unique, immutable, system-controlled identifier of the instance network interface.",
						},
						"name": schema.StringAttribute{
							Computed:    true,
							Description: "Name of the instance network interface.",
						},
						"description": schema.StringAttribute{
							Computed:    true,
							Description: "Description of the instance network interface.",
						},
						"subnet_id": schema.StringAttribute{
							Computed:    true,
							Description: "ID of the VPC subnet to which the instance network interface belongs.",
						},
						"vpc_id": schema.StringAttribute{
							Computed:    true,
							Description: "ID of the VPC to which the instance network interface belongs.",
						},
						"instance_id": schema.StringAttribute{
							Computed:    true,
							Description: "ID of the instance to which the network interface belongs.",
						},
						"primary": schema.BoolAttribute{
							Computed:    true,
							Description: "True if this interface is the primary for the instance to which it's attached.",
						},
						"mac_address": schema.StringAttribute{
							Computed:    true,
							Description: "MAC address assigned to the instance network interface.",
						},
						"ip_stack": schema.SingleNestedAttribute{
							Computed:    true,
							Description: "The VPC-private IP stack for this interface.",
							Attributes: map[string]schema.Attribute{
								"v4": schema.SingleNestedAttribute{
									Computed:    true,
									Description: "VPC-private IPv4 stack for the instance network interface.",
									Attributes: map[string]schema.Attribute{
										"ip": schema.StringAttribute{
											Computed:    true,
											Description: "VPC-private IPv4 address for the instance network interface.",
										},
									},
								},
								"v6": schema.SingleNestedAttribute{
									Computed:    true,
									Description: "VPC-private IPv6 stack for the instance network interface.",
									Attributes: map[string]schema.Attribute{
										"ip": schema.StringAttribute{
											Computed:    true,
											Description: "VPC-private IPv6 address for the instance network interface.",
										},
									},
								},
							},
						},
						"time_created": schema.StringAttribute{
							Computed:    true,
							Description: "Timestamp of when this instance network interface was created.",
						},
						"time_modified": schema.StringAttribute{
							Computed:    true,
							Description: "Timestamp of when this instance network interface was last modified.",
						},
					},
				},
			},
			"external_ips": schema.SingleNestedAttribute{
				Optional:    true,
				Description: "External IP addresses provided to this instance. By default, all instances have outbound connectivity, but no inbound connectivity. These external addresses can be used to provide a fixed, known IP address for making inbound connections to the instance.",
				Validators: []validator.Object{
					instanceExternalIPValidator{},
					objectvalidator.AlsoRequires(path.MatchRoot("network_interfaces")),
				},
				Attributes: map[string]schema.Attribute{
					"ephemeral": schema.SetNestedAttribute{
						Optional:    true,
						Description: "External ephemeral IPs to attach to the instance. Each instance can have at most one IPv4 and one IPv6 ephemeral IP.",
						Validators: []validator.Set{
							setvalidator.SizeBetween(1, 2),
						},
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"pool_id": schema.StringAttribute{
									Optional:            true,
									Computed:            true,
									MarkdownDescription: "ID of the IP pool to allocate from. Conflicts with `ip_version`.",
									Validators: []validator.String{
										oxidevalidator.IsUUID(),
										stringvalidator.ConflictsWith(
											path.MatchRelative().AtParent().AtName("ip_version"),
										),
									},
								},
								"ip_version": schema.StringAttribute{
									Optional:            true,
									Computed:            true,
									MarkdownDescription: "IP version to use when multiple default pools exist. Must be one of `v4` or `v6`. Conflicts with `pool_id`.",
									Validators: []validator.String{
										stringvalidator.ConflictsWith(
											path.MatchRelative().AtParent().AtName("pool_id"),
										),
										stringvalidator.OneOf(
											string(oxide.IpVersionV4),
											string(oxide.IpVersionV6),
										),
									},
								},
							},
						},
					},
					"floating": schema.SetNestedAttribute{
						Optional:    true,
						Description: "External floating IPs to attach to the instance.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"id": schema.StringAttribute{
									Required:    true,
									Description: "The external floating IP ID.",
								},
							},
						},
						Validators: []validator.Set{
							setvalidator.SizeAtLeast(1),
						},
					},
				},
			},
			"attached_external_ips": schema.SingleNestedAttribute{
				Computed:    true,
				Description: "External IP addresses attached to the instance, grouped by kind.",
				Attributes: map[string]schema.Attribute{
					"ephemeral": schema.ListNestedAttribute{
						Computed:    true,
						Description: "Ephemeral external IPs attached to the instance.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"ip": schema.StringAttribute{
									Computed:    true,
									Description: "Ephemeral external IP address.",
								},
								"ip_pool_id": schema.StringAttribute{
									Computed:    true,
									Description: "ID of the IP pool the address was allocated from.",
								},
								"ip_version": schema.StringAttribute{
									Computed:            true,
									MarkdownDescription: "IP version of the address. One of `v4` or `v6`.",
								},
							},
						},
					},
					"floating": schema.ListNestedAttribute{
						Computed:    true,
						Description: "Floating external IPs attached to the instance.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"ip": schema.StringAttribute{
									Computed:    true,
									Description: "Floating external IP address.",
								},
								"id": schema.StringAttribute{
									Computed:    true,
									Description: "ID of the floating IP.",
								},
								"name": schema.StringAttribute{
									Computed:    true,
									Description: "Name of the floating IP.",
								},
								"ip_pool_id": schema.StringAttribute{
									Computed:    true,
									Description: "ID of the IP pool the address was allocated from.",
								},
							},
						},
					},
					"snat": schema.ListNestedAttribute{
						Computed:    true,
						Description: "Shared source NAT addresses used for outbound connectivity only.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"ip": schema.StringAttribute{
									Computed:    true,
									Description: "Source NAT IP address.",
								},
								"ip_pool_id": schema.StringAttribute{
									Computed:    true,
									Description: "ID of the IP pool the address was allocated from.",
								},
								"first_port": schema.Int64Attribute{
									Computed:    true,
									Description: "First port in the range assigned to this instance.",
								},
								"last_port": schema.Int64Attribute{
									Computed:    true,
									Description: "Last port in the range assigned to this instance.",
								},
							},
						},
					},
				},
			},
			"user_data": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: `
User data for instance initialization systems (such as cloud-init).
Must be a Base64-encoded string, as specified in [RFC 4648 § 4](https://datatracker.ietf.org/doc/html/rfc4648#section-4).
Maximum 32 KiB unencoded data.`,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{
				Create: true,
				Read:   true,
				Update: true,
				Delete: true,
			}),
			"id": schema.StringAttribute{
				Computed:    true,
				Description: "Unique, immutable, system-controlled identifier of the instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"time_created": schema.StringAttribute{
				Computed:    true,
				Description: "Timestamp of when this instance was created.",
			},
			"time_modified": schema.StringAttribute{
				Computed:    true,
				Description: "Timestamp of when this instance was last modified.",
			},
			"force_stop": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Whether to override the instance's configured shutdown timeout, if any, and instead hard-stop the instance.",
				Attributes: map[string]schema.Attribute{
					"update": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(false),
						MarkdownDescription: "Force stop during an update. Defaults to `false`.",
					},
					"destroy": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(false),
						MarkdownDescription: "Force stop during a destroy. Defaults to `false`.",
					},
				},
			},
		},
	}
}

func (r *Resource) UpgradeState(ctx context.Context) map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		1: {
			PriorSchema: r.schemaV1(ctx),
			StateUpgrader: func(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
				var oldState modelV1

				resp.Diagnostics.Append(req.State.Get(ctx, &oldState)...)
				if resp.Diagnostics.HasError() {
					return
				}

				// Migrate network interfaces.
				var newNICs []NICResourceModel
				for _, oldNIC := range oldState.NetworkInterfaces {
					newNIC := NICResourceModel{
						Description: oldNIC.Description,
						Name:        oldNIC.Name,
						SubnetID:    oldNIC.SubnetID,
						VPCID:       oldNIC.VPCID,
					}

					// ip_config was optional in schema v1, but it is now
					// required.
					if oldNIC.IPConfig == nil {
						// Ideally we would check the value of ip_config or
						// ip_addr in the user configuration file, but we don't
						// have access to it during state migration, so assume
						// the user has not changed their config and use the
						// default value from previous versions.
						newNIC.IPConfig = IPConfigResourceModel{
							V4: &IPConfigV4ResourceModel{
								IP: types.StringValue(string(oxide.Ipv4AssignmentTypeAuto)),
							},
						}
					} else {
						newNIC.IPConfig = IPConfigResourceModel{}

						if oldNIC.IPConfig.V4 != nil {
							newNIC.IPConfig.V4 = &IPConfigV4ResourceModel{
								IP: oldNIC.IPConfig.V4.IP,
							}
						}

						if oldNIC.IPConfig.V6 != nil {
							newNIC.IPConfig.V6 = &IPConfigV6ResourceModel{
								IP: oldNIC.IPConfig.V6.IP,
							}
						}
					}

					newNICs = append(newNICs, newNIC)
				}

				// Migrate external IPs.
				var newExtIPs *ExternalIPResourceModel
				if oldState.ExternalIPs != nil {
					newExtIPs = &ExternalIPResourceModel{}
					for _, ip := range oldState.ExternalIPs.Ephemeral {
						newExtIPs.Ephemeral = append(
							newExtIPs.Ephemeral,
							EphemeralIPResourceModel(ip),
						)
					}
					for _, ip := range oldState.ExternalIPs.Floating {
						newExtIPs.Floating = append(
							newExtIPs.Floating,
							FloatingIPResourceModel(ip),
						)
					}
				}

				newState := ResourceModel{
					AntiAffinityGroups:        oldState.AntiAffinityGroups,
					AutoRestartPolicy:         oldState.AutoRestartPolicy,
					BootDiskID:                oldState.BootDiskID,
					Description:               oldState.Description,
					DiskAttachments:           oldState.DiskAttachments,
					ExternalIPs:               newExtIPs,
					Hostname:                  oldState.Hostname,
					ID:                        oldState.ID,
					Memory:                    oldState.Memory,
					Name:                      oldState.Name,
					NetworkInterfaces:         newNICs,
					AttachedNetworkInterfaces: oldState.AttachedNetworkInterfaces,
					AttachedExternalIPs: types.ObjectNull(
						AttachedExternalIPsType.AttributeTypes(),
					),
					NCPUs:         oldState.NCPUs,
					ProjectID:     oldState.ProjectID,
					SSHPublicKeys: oldState.SSHPublicKeys,
					StartOnCreate: oldState.StartOnCreate,
					TimeCreated:   oldState.TimeCreated,
					TimeModified:  oldState.TimeModified,
					Timeouts:      oldState.Timeouts,
					UserData:      oldState.UserData,
				}

				resp.Diagnostics.Append(resp.State.Set(ctx, newState)...)
			},
		},
		0: {
			PriorSchema: r.schemaV0(ctx),
			StateUpgrader: func(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
				var oldState modelV0

				resp.Diagnostics.Append(req.State.Get(ctx, &oldState)...)
				if resp.Diagnostics.HasError() {
					return
				}

				// Migrate network interfaces.
				var newNICs []NICResourceModel
				for _, oldNIC := range oldState.NetworkInterfaces {
					newNIC := NICResourceModel{
						Description: oldNIC.Description,
						Name:        oldNIC.Name,
						SubnetID:    oldNIC.SubnetID,
						VPCID:       oldNIC.VPCID,

						// New attribute added in schema v1.
						//
						// Ideally we would check the value of ip_config or
						// ip_addr in the user configuration file, but we don't
						// have access to it during state migration, so assume
						// the user has not changed their config and use the
						// default value from previous versions.
						IPConfig: IPConfigResourceModel{
							V4: &IPConfigV4ResourceModel{
								IP: types.StringValue(string(oxide.Ipv4AssignmentTypeAuto)),
							},
						},
					}
					newNICs = append(newNICs, newNIC)
				}

				// Migrate external IPs.
				var newExtIPs *ExternalIPResourceModel
				if len(oldState.ExternalIPs) > 0 {
					newExtIPs = &ExternalIPResourceModel{}
					for _, oldExtIP := range oldState.ExternalIPs {
						switch oxide.ExternalIpKind(oldExtIP.Type.ValueString()) {
						case oxide.ExternalIpKindEphemeral:
							newExtIPs.Ephemeral = append(
								newExtIPs.Ephemeral,
								EphemeralIPResourceModel{
									PoolID: oldExtIP.ID,
								},
							)

						case oxide.ExternalIpKindFloating:
							newExtIPs.Floating = append(
								newExtIPs.Floating,
								FloatingIPResourceModel{
									ID: oldExtIP.ID,
								},
							)
						}
					}
				}

				newState := ResourceModel{
					AntiAffinityGroups: oldState.AntiAffinityGroups,
					AutoRestartPolicy:  oldState.AutoRestartPolicy,
					BootDiskID:         oldState.BootDiskID,
					Description:        oldState.Description,
					DiskAttachments:    oldState.DiskAttachments,
					ExternalIPs:        newExtIPs,
					Hostname:           oldState.HostName,
					ID:                 oldState.ID,
					Memory:             oldState.Memory,
					Name:               oldState.Name,
					NetworkInterfaces:  newNICs,
					NCPUs:              oldState.NCPUs,
					ProjectID:          oldState.ProjectID,
					SSHPublicKeys:      oldState.SSHPublicKeys,
					StartOnCreate:      oldState.StartOnCreate,
					TimeCreated:        oldState.TimeCreated,
					TimeModified:       oldState.TimeModified,
					Timeouts:           oldState.Timeouts,
					UserData:           oldState.UserData,

					// New attribute added in schema v1.
					//
					// This is a computed attribute, so leave it as a null map
					// that is going to be populated when the state is
					// refreshed.
					AttachedNetworkInterfaces: types.MapNull(AttachedNICType),
					AttachedExternalIPs: types.ObjectNull(
						AttachedExternalIPsType.AttributeTypes(),
					),
				}

				resp.Diagnostics.Append(resp.State.Set(ctx, newState)...)
			},
		},
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *Resource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var plan ResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createTimeout, diags := plan.Timeouts.Create(ctx, shared.DefaultTimeout())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	params := oxide.InstanceCreateParams{
		Project: oxide.NameOrId(plan.ProjectID.ValueString()),
		Body: &oxide.InstanceCreate{
			Description:        plan.Description.ValueString(),
			VirtualPlatform:    oxide.InstanceVirtualPlatform(plan.VirtualPlatform.ValueString()),
			EnableJumboFrames:  plan.EnableJumboFrames.ValueBoolPointer(),
			Name:               oxide.Name(plan.Name.ValueString()),
			Hostname:           oxide.Hostname(plan.Hostname.ValueString()),
			Memory:             oxide.ByteCount(plan.Memory.ValueInt64()),
			Ncpus:              oxide.InstanceCpuCount(plan.NCPUs.ValueInt64()),
			Start:              plan.StartOnCreate.ValueBoolPointer(),
			StopTimeoutSeconds: oxide.StopTimeoutSeconds(plan.StopTimeout.ValueInt64()),
			UserData:           plan.UserData.ValueString(),
		},
	}

	// Add auto-restart policy if any.
	if !plan.AutoRestartPolicy.IsNull() {
		params.Body.AutoRestartPolicy = oxide.InstanceAutoRestartPolicy(
			plan.AutoRestartPolicy.ValueString(),
		)
	}

	// Add CPU platform if any.
	if !plan.CPUPlatform.IsNull() {
		params.Body.CpuPlatform = oxide.InstanceCpuPlatform(
			plan.CPUPlatform.ValueString(),
		)
	}

	// Add boot disk if any.
	if !plan.BootDiskID.IsNull() {
		// Validate whether the boot disk ID is included in `attachments`
		// This is necessary as the response from InstanceDiskList includes
		// the boot disk and would result in an inconsistent state in terraform
		isBootIDPresent, err := attrValueSliceContains(
			plan.DiskAttachments.Elements(),
			plan.BootDiskID.ValueString(),
		)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error unquoting disk attachments",
				"Validation error: "+err.Error(),
			)
			return
		}

		if !isBootIDPresent {
			resp.Diagnostics.AddError(
				"Validation error",
				"Boot disk ID should be part of `disk_attachments`",
			)
			return
		}

		diskParams := oxide.DiskViewParams{
			Disk: oxide.NameOrId(plan.BootDiskID.ValueString()),
		}
		diskView, err := r.client.DiskView(ctx, diskParams)
		if err != nil {
			resp.Diagnostics.AddError(
				"Error retrieving boot disk information",
				"API error: "+err.Error(),
			)
			return
		}
		params.Body.BootDisk = oxide.InstanceDiskAttachment{
			Value: &oxide.InstanceDiskAttachmentAttach{
				Name: diskView.Name,
			},
		}
	}

	sshKeys, diags := shared.NewNameOrIdList(plan.SSHPublicKeys)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	params.Body.SshPublicKeys = sshKeys

	antiAffinityGroupIDs, diags := shared.NewNameOrIdList(plan.AntiAffinityGroups)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	params.Body.AntiAffinityGroups = antiAffinityGroupIDs

	disks, diags := newDiskAttachmentsOnCreate(ctx, r.client, plan.DiskAttachments)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The control plane API counts the BootDisk and the Disk attachments when it calculates the
	// limit on disk attachments. If bootdisk is set explicitly, we don't want it to be in the API
	// call, but we need it in the state entry.
	params.Body.Disks = FilterBootDiskFromDisks(disks, params.Body.BootDisk)

	externalIPs := newExternalIPsOnCreate(plan.ExternalIPs)
	params.Body.ExternalIps = externalIPs

	nics, diags := newNetworkInterfaceAttachment(ctx, r.client, plan.NetworkInterfaces)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	params.Body.NetworkInterfaces = nics

	instance, err := r.client.InstanceCreate(ctx, params)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating instance",
			"API error: "+err.Error(),
		)
		return
	}

	tflog.Trace(
		ctx,
		fmt.Sprintf("created instance with ID: %v", instance.Id),
		map[string]any{"success": true},
	)

	// Map response body to schema and populate Computed attribute values
	plan.EnableJumboFrames = types.BoolPointerValue(instance.EnableJumboFrames)
	plan.ID = types.StringValue(instance.Id)
	plan.Hostname = types.StringValue(instance.Hostname)
	plan.TimeCreated = types.StringValue(instance.TimeCreated.String())
	plan.TimeModified = types.StringValue(instance.TimeModified.String())

	// Populate Computed attribute values about external IPs.
	instExternalIPs, attachedExternalIPs, diags := newAttachedExternalIPResourceModel(
		ctx,
		r.client,
		plan,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	for i, ip := range instExternalIPs.Ephemeral {
		plan.ExternalIPs.Ephemeral[i].PoolID = ip.PoolID
		plan.ExternalIPs.Ephemeral[i].IPVersion = ip.IPVersion
	}

	plan.AttachedExternalIPs, diags = types.ObjectValueFrom(
		ctx,
		AttachedExternalIPsType.AttributeTypes(),
		attachedExternalIPs,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Populate Computed attribute values about network interfaces.
	_, attachedNICs, diags := newAttachedNetworkInterfacesModel(ctx, r.client, plan)
	if diags.HasError() {
		resp.Diagnostics.Append(diags...)
		return
	}

	plan.AttachedNetworkInterfaces, diags = types.MapValueFrom(
		ctx, AttachedNICType, attachedNICs,
	)
	if diags.HasError() {
		resp.Diagnostics.Append(diags...)
		return
	}

	// Save plan into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Read refreshes the Terraform state with the latest data.
func (r *Resource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var state ResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	readTimeout, diags := state.Timeouts.Read(ctx, shared.DefaultTimeout())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	params := oxide.InstanceViewParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
	}
	instance, err := r.client.InstanceView(ctx, params)
	if err != nil {
		if errors.Is(err, oxide.ErrHTTP404) {
			// Remove resource from state during a refresh
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Unable to read instance:",
			"API error: "+err.Error(),
		)
		return
	}

	tflog.Trace(
		ctx,
		fmt.Sprintf("read instance with ID: %v", instance.Id),
		map[string]any{"success": true},
	)

	if instance.BootDiskId != "" {
		state.BootDiskID = types.StringValue(instance.BootDiskId)
	}
	if instance.AutoRestartPolicy != "" {
		state.AutoRestartPolicy = types.StringValue(string(instance.AutoRestartPolicy))
	}
	if instance.CpuPlatform != "" {
		state.CPUPlatform = types.StringValue(string(instance.CpuPlatform))
	}
	state.VirtualPlatform = types.StringValue(string(instance.VirtualPlatform))
	state.Description = types.StringValue(instance.Description)
	state.EnableJumboFrames = types.BoolPointerValue(instance.EnableJumboFrames)
	state.Hostname = types.StringValue(string(instance.Hostname))
	state.ID = types.StringValue(instance.Id)
	state.Memory = types.Int64Value(int64(instance.Memory))
	state.Name = types.StringValue(string(instance.Name))
	state.NCPUs = types.Int64Value(int64(instance.Ncpus))
	state.ProjectID = types.StringValue(instance.ProjectId)
	state.StopTimeout = types.Int64Value(int64(instance.StopTimeoutSeconds))
	state.TimeCreated = types.StringValue(instance.TimeCreated.String())
	state.TimeModified = types.StringValue(instance.TimeModified.String())

	externalIPs, attachedExternalIPs, diags := newAttachedExternalIPResourceModel(
		ctx,
		r.client,
		state,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// If the current attached external IPs list is empty (i.e. no non-snat IPs), write `nil` to the
	// state. This represents an instance with an unspecified `external_ips` block.
	if externalIPs.Empty() {
		externalIPs = nil
	}
	state.ExternalIPs = externalIPs
	state.AttachedExternalIPs, diags = types.ObjectValueFrom(
		ctx,
		AttachedExternalIPsType.AttributeTypes(),
		attachedExternalIPs,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	keySet, diags := newAssociatedSSHKeysOnCreateSet(ctx, r.client, state.ID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only set the SSH key list if there are any associated keys
	if len(keySet.Elements()) > 0 {
		state.SSHPublicKeys = keySet
	}

	antiAffinityGroupSet, diags := newAssociatedAntiAffinityGroupsOnCreateSet(
		ctx,
		r.client,
		state.ID.ValueString(),
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only set the anti-affinity group list if there are any associated groups
	if len(antiAffinityGroupSet.Elements()) > 0 {
		state.AntiAffinityGroups = antiAffinityGroupSet
	}

	diskSet, diags := newAttachedDisksSet(ctx, r.client, state.ID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only set the disk list if there are disk attachments
	if len(diskSet.Elements()) > 0 {
		state.DiskAttachments = diskSet
	}

	nicSet, attachedNICs, diags := newAttachedNetworkInterfacesModel(ctx, r.client, state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	state.AttachedNetworkInterfaces, diags = types.MapValueFrom(
		ctx, AttachedNICType, attachedNICs,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only populate NICs if there are associated NICs to avoid drift
	if len(nicSet) > 0 {
		state.NetworkInterfaces = nicSet
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *Resource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var plan ResourceModel
	var state ResourceModel

	// Read Terraform plan data into the plan model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Read Terraform prior state data into the state model to retrieve ID
	// which is a computed attribute, so it won't show up in the plan.
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	updateTimeout, diags := state.Timeouts.Update(ctx, shared.DefaultTimeout())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()

	// The instance must be stopped for all updates
	stopParams := oxide.InstanceStopParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
	}
	if plan.ForceStop != nil && !plan.ForceStop.Update.IsNull() {
		stopParams.Force = plan.ForceStop.Update.ValueBoolPointer()
	}
	_, err := r.client.InstanceStop(ctx, stopParams)
	if err != nil {
		if !errors.Is(err, oxide.ErrHTTP404) {
			resp.Diagnostics.AddError(
				"Unable to stop instance:",
				"API error: "+err.Error(),
			)
			return
		}
	}

	diags = waitForInstanceStop(ctx, r.client, updateTimeout, state.ID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Trace(
		ctx,
		fmt.Sprintf("stopped instance with ID: %v", state.ID.ValueString()),
		map[string]any{"success": true},
	)

	// Update disk attachments
	//
	// We attach new disks first in case the new boot disk is one of the newly added
	// disks
	planDisks := plan.DiskAttachments.Elements()
	stateDisks := state.DiskAttachments.Elements()

	// Check plan and if it has an ID that the state doesn't then attach it
	disksToAttach := shared.SliceDiff(planDisks, stateDisks)
	resp.Diagnostics.Append(attachDisks(ctx, r.client, disksToAttach, state.ID.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Update instance only if configurable instance params change.
	// Due to the design of the API, when updating an instance all
	// parameters must be set. This means we set all of the parameters
	// even if only a single one changed.
	if state.AutoRestartPolicy != plan.AutoRestartPolicy ||
		state.BootDiskID != plan.BootDiskID ||
		state.CPUPlatform != plan.CPUPlatform ||
		state.EnableJumboFrames != plan.EnableJumboFrames ||
		state.Memory != plan.Memory ||
		state.NCPUs != plan.NCPUs ||
		state.StopTimeout != plan.StopTimeout ||
		state.VirtualPlatform != plan.VirtualPlatform {

		params := oxide.InstanceUpdateParams{
			Instance: oxide.NameOrId(state.ID.ValueString()),
			Body: &oxide.InstanceUpdate{
				EnableJumboFrames:  plan.EnableJumboFrames.ValueBoolPointer(),
				Memory:             oxide.ByteCount(plan.Memory.ValueInt64()),
				Ncpus:              oxide.InstanceCpuCount(plan.NCPUs.ValueInt64()),
				StopTimeoutSeconds: oxide.StopTimeoutSeconds(plan.StopTimeout.ValueInt64()),
				VirtualPlatform: oxide.InstanceVirtualPlatform(
					plan.VirtualPlatform.ValueString(),
				),
			},
		}
		if !plan.AutoRestartPolicy.IsNull() {
			params.Body.AutoRestartPolicy = (*oxide.InstanceAutoRestartPolicy)(
				plan.AutoRestartPolicy.ValueStringPointer(),
			)
		}
		if !plan.CPUPlatform.IsNull() {
			params.Body.CpuPlatform = (*oxide.InstanceCpuPlatform)(
				plan.CPUPlatform.ValueStringPointer(),
			)
		}
		if !plan.BootDiskID.IsNull() {
			params.Body.BootDisk = (*oxide.NameOrId)(plan.BootDiskID.ValueStringPointer())
		}
		instance, err := r.client.InstanceUpdate(ctx, params)
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to read instance:",
				"API error: "+err.Error(),
			)
			return
		}

		tflog.Trace(ctx, fmt.Sprintf(
			"updated boot disk forinstance with ID: %v",
			instance.Id,
		), map[string]any{"success": true},
		)
	}

	// Check state and if it has an ID that the plan doesn't then detach it
	//
	// We only detach disks once we have made changes to the boot disk (if any)
	// in case we need to remove the previous boot disk
	disksToDetach := shared.SliceDiff(stateDisks, planDisks)
	resp.Diagnostics.Append(detachDisks(ctx, r.client, disksToDetach, state.ID.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Update NICs and external IPs.
	//
	// These attributes are related, and must be updated in a particular order,
	// because the external IP versions that can be attached to an instance
	// depends on the network interface IP stack version.

	// Detach external IPs to free the network interface.
	//
	// For example, if there are IPv6 external IPs left, we can't remove IPv6
	// network interfaces.
	resp.Diagnostics.Append(
		detachExternalIPs(
			ctx, r.client, state.ID.ValueString(),
			state.ExternalIPs, plan.ExternalIPs,
		)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Remove network interfaces to allow potentially conflicting adds.
	//
	// For example, each network interface needs to be in a separate subnet, so
	// we must first make room for new network interface if it is replacing one
	// in the same subnet.
	nicsToDelete := shared.SliceDiffByID(
		state.NetworkInterfaces,
		plan.NetworkInterfaces,
		func(e NICResourceModel) any {
			return e.Hash()
		},
	)

	var attachedNICs map[string]AttachedNICResourceModel
	resp.Diagnostics.Append(
		state.AttachedNetworkInterfaces.ElementsAs(ctx, &attachedNICs, false)...,
	)
	if resp.Diagnostics.HasError() {
		return
	}

	attachedNICToDelete := []AttachedNICResourceModel{}
	for _, n := range nicsToDelete {
		if attachedNIC, ok := attachedNICs[n.Name.ValueString()]; ok {
			attachedNICToDelete = append(attachedNICToDelete, attachedNIC)
		}
	}
	resp.Diagnostics.Append(deleteNICs(ctx, r.client, attachedNICToDelete)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Add new network interfaces.
	nicsToCreate := shared.SliceDiffByID(
		plan.NetworkInterfaces,
		state.NetworkInterfaces,
		func(e NICResourceModel) any {
			return e.Hash()
		},
	)
	resp.Diagnostics.Append(createNICs(ctx, r.client, nicsToCreate, state.ID.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Add new external IPs.
	resp.Diagnostics.Append(
		attachExternalIPs(
			ctx,
			r.client,
			state.ID.ValueString(),
			state.ExternalIPs,
			plan.ExternalIPs,
		)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Update anti-affinity groups
	planAntiAffinityGroups := plan.AntiAffinityGroups.Elements()
	stateAntiAffinityGroups := state.AntiAffinityGroups.Elements()

	// Check plan and if it has an ID that the state doesn't then add it
	antiAffinityGroupsToAdd := shared.SliceDiff(planAntiAffinityGroups, stateAntiAffinityGroups)
	resp.Diagnostics.Append(
		addAntiAffinityGroups(ctx, r.client, antiAffinityGroupsToAdd, state.ID.ValueString())...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Check state and if it has an ID that the plan doesn't then remove it
	antiAffinityGroupsToRemove := shared.SliceDiff(stateAntiAffinityGroups, planAntiAffinityGroups)
	resp.Diagnostics.Append(
		removeAntiAffinityGroups(
			ctx,
			r.client,
			antiAffinityGroupsToRemove,
			state.ID.ValueString(),
		)...)
	if resp.Diagnostics.HasError() {
		return
	}

	startParams := oxide.InstanceStartParams{Instance: oxide.NameOrId(state.ID.ValueString())}
	_, err = r.client.InstanceStart(ctx, startParams)
	if err != nil {
		if !errors.Is(err, oxide.ErrHTTP404) {
			resp.Diagnostics.AddError(
				"Unable to start instance:",
				"API error: "+err.Error(),
			)
			return
		}
	}

	// Read instance to retrieve modified time value if this is the only update we are doing
	params := oxide.InstanceViewParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
	}
	instance, err := r.client.InstanceView(ctx, params)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read instance:",
			"API error: "+err.Error(),
		)
		return
	}

	tflog.Trace(
		ctx,
		fmt.Sprintf("read instance with ID: %v", instance.Id),
		map[string]any{"success": true},
	)

	// Map response body to schema and populate Computed attribute values
	plan.EnableJumboFrames = types.BoolPointerValue(instance.EnableJumboFrames)
	plan.ID = types.StringValue(instance.Id)
	plan.Hostname = types.StringValue(instance.Hostname)
	plan.ProjectID = types.StringValue(instance.ProjectId)
	plan.TimeCreated = types.StringValue(instance.TimeCreated.String())
	plan.TimeModified = types.StringValue(instance.TimeModified.String())

	// We use the plan here instead of the state to capture the desired IP pool ID
	// value for the ephemeral external IP rather than the previous value.
	externalIPs, attachedExternalIPs, diags := newAttachedExternalIPResourceModel(
		ctx,
		r.client,
		plan,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !externalIPs.Empty() {
		plan.ExternalIPs = externalIPs
	}
	plan.AttachedExternalIPs, diags = types.ObjectValueFrom(
		ctx,
		AttachedExternalIPsType.AttributeTypes(),
		attachedExternalIPs,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// TODO: should I do this or read from the newly created ones?
	diskSet, diags := newAttachedDisksSet(ctx, r.client, state.ID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only set the disk list if there are disk attachments
	if len(diskSet.Elements()) > 0 {
		plan.DiskAttachments = diskSet
	}

	// TODO: should I do this or read from the newly created ones?
	nicModel, attachedNICs, diags := newAttachedNetworkInterfacesModel(ctx, r.client, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	plan.AttachedNetworkInterfaces, diags = types.MapValueFrom(
		ctx, AttachedNICType, attachedNICs,
	)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only populate NICs if there are associated NICs to avoid drift
	if len(nicModel) > 0 {
		plan.NetworkInterfaces = nicModel
	}

	// Save plan into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *Resource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var state ResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	deleteTimeout, diags := state.Timeouts.Delete(ctx, shared.DefaultTimeout())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()

	params := oxide.InstanceStopParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
	}
	if state.ForceStop != nil && !state.ForceStop.Destroy.IsNull() {
		params.Force = state.ForceStop.Destroy.ValueBoolPointer()
	}
	_, err := r.client.InstanceStop(ctx, params)
	if err != nil {
		if !errors.Is(err, oxide.ErrHTTP404) {
			resp.Diagnostics.AddError(
				"Unable to stop instance:",
				"API error: "+err.Error(),
			)
			return
		}
	}

	diags = waitForInstanceStop(ctx, r.client, deleteTimeout, state.ID.ValueString())
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Trace(
		ctx,
		fmt.Sprintf("stopped instance with ID: %v", state.ID.ValueString()),
		map[string]any{"success": true},
	)

	params2 := oxide.InstanceDeleteParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
	}
	if err := r.client.InstanceDelete(ctx, params2); err != nil {
		if !errors.Is(err, oxide.ErrHTTP404) {
			resp.Diagnostics.AddError(
				"Unable to delete instance:",
				"API error: "+err.Error(),
			)
			return
		}
	}
	tflog.Trace(
		ctx,
		fmt.Sprintf("deleted instance with ID: %v", state.ID.ValueString()),
		map[string]any{"success": true},
	)
}

func waitForInstanceStop(
	ctx context.Context,
	client *oxide.Client,
	timeout time.Duration,
	instanceID string,
) diag.Diagnostics {
	var diags diag.Diagnostics

	stateConfig := retry.StateChangeConf{
		PollInterval: time.Second,
		Delay:        time.Second,
		Pending: []string{
			string(oxide.InstanceStateCreating),
			string(oxide.InstanceStateStarting),
			string(oxide.InstanceStateRunning),
			string(oxide.InstanceStateStopping),
			string(oxide.InstanceStateRebooting),
			string(oxide.InstanceStateMigrating),
			string(oxide.InstanceStateRepairing),
		},
		Target:  []string{string(oxide.InstanceStateStopped)},
		Timeout: timeout,
		Refresh: func() (any, string, error) {
			tflog.Info(ctx, fmt.Sprintf("checking on state of instance: %v", instanceID))
			params := oxide.InstanceViewParams{
				Instance: oxide.NameOrId(instanceID),
			}
			instance, err := client.InstanceView(ctx, params)
			if err != nil {
				if !errors.Is(err, oxide.ErrHTTP404) {
					return nil, "nil", fmt.Errorf(
						"while polling for the status of instance %v: %v",
						instanceID,
						err,
					)
				}
				return instance, "", nil
			}
			tflog.Trace(
				ctx,
				fmt.Sprintf("read instance with ID: %v", instanceID),
				map[string]any{"success": true},
			)
			return instance, string(instance.RunState), nil
		},
	}
	if _, err := stateConfig.WaitForStateContext(ctx); err != nil {
		if !errors.Is(err, oxide.ErrHTTP404) {
			diags.AddError(
				"Error stopping instance",
				"API error: "+err.Error(),
			)
		}
		return diags
	}

	return nil
}

func newAttachedDisksSet(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
) (types.Set, diag.Diagnostics) {
	var diags diag.Diagnostics

	params := oxide.InstanceDiskListParams{
		Limit:    oxide.NewPointer(1000000000),
		Instance: oxide.NameOrId(instanceID),
	}
	disks, err := client.InstanceDiskList(ctx, params)
	if err != nil {
		diags.AddError(
			"Unable to list attached disks:",
			"API error: "+err.Error(),
		)
		return types.SetNull(types.StringType), diags
	}

	d := []attr.Value{}
	for _, disk := range disks.Items {
		id := types.StringValue(disk.Id)
		d = append(d, id)
	}
	diskSet, diags := types.SetValue(types.StringType, d)
	diags.Append(diags...)
	if diags.HasError() {
		return types.SetNull(types.StringType), diags
	}

	return diskSet, nil
}

func newAssociatedSSHKeysOnCreateSet(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
) (types.Set, diag.Diagnostics) {
	var diags diag.Diagnostics

	params := oxide.InstanceSshPublicKeyListParams{
		Limit:    oxide.NewPointer(1000000000),
		Instance: oxide.NameOrId(instanceID),
	}
	keys, err := client.InstanceSshPublicKeyList(ctx, params)
	if err != nil {
		diags.AddError(
			"Unable to list associated SSH keys:",
			"API error: "+err.Error(),
		)
		return types.SetNull(types.StringType), diags
	}

	d := []attr.Value{}
	for _, key := range keys.Items {
		id := types.StringValue(key.Id)
		d = append(d, id)
	}
	keySet, diags := types.SetValue(types.StringType, d)
	diags.Append(diags...)
	if diags.HasError() {
		return types.SetNull(types.StringType), diags
	}

	return keySet, nil
}

func newAssociatedAntiAffinityGroupsOnCreateSet(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
) (types.Set, diag.Diagnostics) {
	var diags diag.Diagnostics

	params := oxide.InstanceAntiAffinityGroupListParams{
		Limit:    oxide.NewPointer(1000000000),
		Instance: oxide.NameOrId(instanceID),
	}
	groups, err := client.InstanceAntiAffinityGroupList(ctx, params)
	if err != nil {
		diags.AddError(
			"Unable to list associated anti-affinity groups:",
			"API error: "+err.Error(),
		)
		return types.SetNull(types.StringType), diags
	}

	d := []attr.Value{}
	for _, group := range groups.Items {
		id := types.StringValue(group.Id)
		d = append(d, id)
	}
	groupSet, diags := types.SetValue(types.StringType, d)
	diags.Append(diags...)
	if diags.HasError() {
		return types.SetNull(types.StringType), diags
	}

	return groupSet, nil
}

func newNetworkInterfaceAttachment(
	ctx context.Context,
	client *oxide.Client,
	model []NICResourceModel,
) (
	oxide.InstanceNetworkInterfaceAttachment, diag.Diagnostics) {
	var diags diag.Diagnostics

	if len(model) == 0 {
		return oxide.InstanceNetworkInterfaceAttachment{
			Value: &oxide.InstanceNetworkInterfaceAttachmentNone{},
		}, diags
	}

	var nicParams []oxide.InstanceNetworkInterfaceCreate
	for _, planNIC := range model {
		names, diags := retrieveVPCandSubnetNames(ctx, client, planNIC.VPCID.ValueString(),
			planNIC.SubnetID.ValueString())
		diags.Append(diags...)
		if diags.HasError() {
			return oxide.InstanceNetworkInterfaceAttachment{}, diags
		}

		nic := oxide.InstanceNetworkInterfaceCreate{
			Description: planNIC.Description.ValueString(),
			Name:        oxide.Name(planNIC.Name.ValueString()),
			SubnetName:  oxide.Name(names.subnet),
			VpcName:     oxide.Name(names.vpc),
			IpConfig:    newIPStackCreate(planNIC),
		}
		nicParams = append(nicParams, nic)
	}

	nicAttachment := oxide.InstanceNetworkInterfaceAttachment{
		Value: &oxide.InstanceNetworkInterfaceAttachmentCreate{
			Params: nicParams,
		},
	}
	return nicAttachment, nil
}

func newAttachedNetworkInterfacesModel(
	ctx context.Context,
	client *oxide.Client,
	state ResourceModel,
) (
	[]NICResourceModel, map[string]AttachedNICResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics

	// Store network interfaces from state or plan in a map for quick retrieval
	// of write-only attribute values that are preserved from the state or plan
	// instead of read from the API.
	stateIPConfigs := make(map[string]IPConfigResourceModel)
	for _, nic := range state.NetworkInterfaces {
		stateIPConfigs[nic.Name.ValueString()] = nic.IPConfig
	}

	params := oxide.InstanceNetworkInterfaceListParams{
		Instance: oxide.NameOrId(state.ID.ValueString()),
		Limit:    oxide.NewPointer(1000000000),
	}
	nics, err := client.InstanceNetworkInterfaceList(ctx, params)
	if err != nil {
		diags.AddError(
			"Unable to read instance network interfaces:",
			"API error: "+err.Error(),
		)
		return []NICResourceModel{}, nil, diags
	}

	nicSet := []NICResourceModel{}
	attachedNICs := make(map[string]AttachedNICResourceModel)
	for _, nic := range nics.Items {
		ipStack, err := newAttachedNetworkInterfacesIPStackResourceModel(nic.IpStack)
		if err != nil {
			diags.AddError(
				"Unable to read instance network interfaces:",
				"API error: "+err.Error(),
			)
			return []NICResourceModel{}, nil, diags
		}

		nicSet = append(nicSet, NICResourceModel{
			Description: types.StringValue(nic.Description),
			IPConfig:    stateIPConfigs[string(nic.Name)],
			Name:        types.StringValue(string(nic.Name)),
			SubnetID:    types.StringValue(nic.SubnetId),
			VPCID:       types.StringValue(nic.VpcId),
		})

		attachedNICs[string(nic.Name)] = AttachedNICResourceModel{
			ID:           types.StringValue(nic.Id),
			Name:         types.StringValue(string(nic.Name)),
			Description:  types.StringValue(nic.Description),
			SubnetID:     types.StringValue(nic.SubnetId),
			VPCID:        types.StringValue(nic.VpcId),
			InstanceID:   types.StringValue(nic.InstanceId),
			Primary:      types.BoolPointerValue(nic.Primary),
			MAC:          types.StringValue(string(nic.Mac)),
			IPStack:      ipStack,
			TimeCreated:  types.StringValue(nic.TimeCreated.String()),
			TimeModified: types.StringValue(nic.TimeModified.String()),
		}
	}
	if diags.HasError() {
		return []NICResourceModel{}, nil, diags
	}

	return nicSet, attachedNICs, nil
}

// newAttachedNetworkInterfacesIPStackResourceModel parses a network interface IP stack
// from the API to a resource model.
func newAttachedNetworkInterfacesIPStackResourceModel(
	stack oxide.PrivateIpStack,
) (IPStackResourceModel, error) {
	switch s := stack.Value.(type) {
	case *oxide.PrivateIpStackV4:
		return IPStackResourceModel{
			V4: &IPStackV4ResourceModel{
				IP: types.StringValue(s.Value.Ip),
			},
		}, nil

	case *oxide.PrivateIpStackV6:
		return IPStackResourceModel{
			V6: &IPStackV6ResourceModel{
				IP: types.StringValue(s.Value.Ip),
			},
		}, nil

	case *oxide.PrivateIpStackDualStack:
		return IPStackResourceModel{
			V4: &IPStackV4ResourceModel{
				IP: types.StringValue(s.Value.V4.Ip),
			},
			V6: &IPStackV6ResourceModel{
				IP: types.StringValue(s.Value.V6.Ip),
			},
		}, nil

	default:
		return IPStackResourceModel{}, fmt.Errorf(
			"unexpected IP stack type %T",
			stack.Value,
		)
	}
}

// newAttachedExternalIPResourceModel fetches the external IP addresses for the instance
// specified by model, keeping the IP pool ID from the ephemeral external IP
// from the model if one is present.
func newAttachedExternalIPResourceModel(
	ctx context.Context,
	client *oxide.Client,
	model ResourceModel,
) (
	*ExternalIPResourceModel, *AttachedExternalIPsModel, diag.Diagnostics) {
	var diags diag.Diagnostics

	externalIPResponse, err := client.InstanceExternalIpList(
		ctx,
		oxide.InstanceExternalIpListParams{
			Instance: oxide.NameOrId(model.ID.ValueString()),
		},
	)
	if err != nil {
		diags.AddError(
			"Unable to list instance external ips:",
			"API error: "+err.Error(),
		)
		return nil, nil, diags
	}

	externalIPs := &ExternalIPResourceModel{}
	attachedExternalIPs := &AttachedExternalIPsModel{
		Ephemeral: []AttachedEphemeralIPModel{},
		Floating:  []AttachedFloatingIPModel{},
		SNAT:      []AttachedSNATIPModel{},
	}
	for _, ip := range externalIPResponse.Items {
		switch v := ip.Value.(type) {
		case *oxide.ExternalIpEphemeral:
			// The API requires the IP version to delete ephemeral IPs, but it
			// doesn't return the original value, so infer it from the shape of
			// the IP address so it is always present in state, even if the
			// user does not provide it.
			var ipVersion string
			if shared.IsIPv4(v.Ip) {
				ipVersion = string(oxide.IpVersionV4)
			} else if shared.IsIPv6(v.Ip) {
				ipVersion = string(oxide.IpVersionV6)
			}

			externalIPs.Ephemeral = append(externalIPs.Ephemeral, EphemeralIPResourceModel{
				PoolID:    types.StringValue(v.IpPoolId),
				IPVersion: types.StringValue(ipVersion),
			})
			attachedExternalIPs.Ephemeral = append(
				attachedExternalIPs.Ephemeral,
				AttachedEphemeralIPModel{
					IP:        types.StringValue(v.Ip),
					IPPoolID:  types.StringValue(v.IpPoolId),
					IPVersion: types.StringValue(ipVersion),
				},
			)

		case *oxide.ExternalIpFloating:
			externalIPs.Floating = append(externalIPs.Floating, FloatingIPResourceModel{
				ID: types.StringValue(v.Id),
			})
			attachedExternalIPs.Floating = append(
				attachedExternalIPs.Floating,
				AttachedFloatingIPModel{
					IP:       types.StringValue(v.Ip),
					ID:       types.StringValue(v.Id),
					Name:     types.StringValue(string(v.Name)),
					IPPoolID: types.StringValue(v.IpPoolId),
				},
			)

		case *oxide.ExternalIpSnat:
			attachedExternalIPs.SNAT = append(
				attachedExternalIPs.SNAT,
				AttachedSNATIPModel{
					IP:        types.StringValue(v.Ip),
					IPPoolID:  types.StringValue(v.IpPoolId),
					FirstPort: types.Int64Value(int64(*v.FirstPort)),
					LastPort:  types.Int64Value(int64(*v.LastPort)),
				},
			)

		default:
			diags.AddError(
				"Invalid external IP kind:",
				fmt.Sprintf("Encountered unexpected external IP type: %T", ip.Value),
			)
		}
	}

	return externalIPs, attachedExternalIPs, diags
}

type vpcAndSubnetNames struct {
	vpc    string
	subnet string
}

func retrieveVPCandSubnetNames(ctx context.Context, client *oxide.Client, vpcID, subnetID string) (
	vpcAndSubnetNames, diag.Diagnostics) {
	var diags diag.Diagnostics
	// This is an unfortunate result of having the create body use names as identifiers
	// but the body return IDs. making two API calls to retrieve VPC and subnet names.
	// Using IDs only for the provider schema as names are mutable.
	params := oxide.VpcViewParams{
		Vpc: oxide.NameOrId(vpcID),
	}
	vpc, err := client.VpcView(ctx, params)
	if err != nil {
		diags.AddError(
			"Unable to read information about corresponding VPC:",
			"API error: "+err.Error(),
		)
		return vpcAndSubnetNames{}, diags
	}
	tflog.Trace(ctx, fmt.Sprintf("read VPC with ID: %v", vpcID), map[string]any{"success": true})

	params2 := oxide.VpcSubnetViewParams{
		Subnet: oxide.NameOrId(subnetID),
	}
	subnet, err := client.VpcSubnetView(ctx, params2)
	if err != nil {
		diags.AddError(
			"Unable to read information about corresponding subnet:",
			"API error: "+err.Error(),
		)
		return vpcAndSubnetNames{}, diags
	}
	tflog.Trace(ctx, fmt.Sprintf("read subnet with ID: %v", subnetID),
		map[string]any{"success": true})

	return vpcAndSubnetNames{
		vpc:    string(vpc.Name),
		subnet: string(subnet.Name),
	}, nil
}

func newDiskAttachmentsOnCreate(
	ctx context.Context,
	client *oxide.Client,
	diskIDs types.Set,
) ([]oxide.InstanceDiskAttachment, diag.Diagnostics) {
	var diags diag.Diagnostics
	var disks = []oxide.InstanceDiskAttachment{}
	for _, diskAttch := range diskIDs.Elements() {
		diskID, err := strconv.Unquote(diskAttch.String())
		if err != nil {
			diags.AddError(
				"Error retrieving disk information",
				"Disk ID parse error: "+err.Error(),
			)
			return []oxide.InstanceDiskAttachment{}, diags
		}

		params := oxide.DiskViewParams{
			Disk: oxide.NameOrId(diskID),
		}
		disk, err := client.DiskView(ctx, params)
		if err != nil {
			diags.AddError(
				"Error retrieving disk information",
				"API error: "+err.Error(),
			)
			return []oxide.InstanceDiskAttachment{}, diags
		}

		da := oxide.InstanceDiskAttachment{
			Value: &oxide.InstanceDiskAttachmentAttach{
				Name: disk.Name,
			},
		}
		disks = append(disks, da)
	}

	return disks, diags
}

func diskAttachmentName(d oxide.InstanceDiskAttachment) oxide.Name {
	switch v := d.Value.(type) {
	case *oxide.InstanceDiskAttachmentAttach:
		return v.Name
	case *oxide.InstanceDiskAttachmentCreate:
		return v.Name
	default:
		return ""
	}
}

func FilterBootDiskFromDisks(
	disks []oxide.InstanceDiskAttachment,
	bootDisk oxide.InstanceDiskAttachment,
) []oxide.InstanceDiskAttachment {
	bootName := diskAttachmentName(bootDisk)
	if bootName == "" {
		return disks
	}

	var filteredDisks = []oxide.InstanceDiskAttachment{}
	for _, disk := range disks {
		if diskAttachmentName(disk) == bootName {
			continue
		}
		filteredDisks = append(filteredDisks, disk)
	}
	return filteredDisks
}

func newExternalIPsOnCreate(externalIPs *ExternalIPResourceModel) []oxide.ExternalIpCreate {
	if externalIPs == nil {
		return nil
	}

	var ips []oxide.ExternalIpCreate

	for _, ip := range externalIPs.Ephemeral {
		if pool := ip.PoolID.ValueString(); pool != "" {
			ips = append(ips, oxide.ExternalIpCreate{
				Value: &oxide.ExternalIpCreateEphemeral{
					PoolSelector: oxide.PoolSelector{
						Value: &oxide.PoolSelectorExplicit{Pool: oxide.NameOrId(pool)},
					},
				},
			})
		} else {
			ips = append(ips, oxide.ExternalIpCreate{
				Value: &oxide.ExternalIpCreateEphemeral{
					PoolSelector: oxide.PoolSelector{
						Value: &oxide.PoolSelectorAuto{
							IpVersion: oxide.IpVersion(ip.IPVersion.ValueString()),
						},
					},
				},
			})
		}
	}

	for _, ip := range externalIPs.Floating {
		ips = append(ips, oxide.ExternalIpCreate{
			Value: &oxide.ExternalIpCreateFloating{
				FloatingIp: oxide.NameOrId(ip.ID.ValueString()),
			},
		})
	}

	return ips
}

func newIPStackCreate(model NICResourceModel) oxide.PrivateIpStackCreate {
	if model.IPConfig.V4 != nil && model.IPConfig.V6 != nil {
		return oxide.PrivateIpStackCreate{
			Value: &oxide.PrivateIpStackCreateDualStack{
				Value: newIPStackCreateDualStack(model.IPConfig.V4, model.IPConfig.V6),
			},
		}
	}

	if model.IPConfig.V6 != nil {
		return oxide.PrivateIpStackCreate{
			Value: &oxide.PrivateIpStackCreateV6{
				Value: newIPStackCreateV6(model.IPConfig.V6),
			},
		}
	}

	return oxide.PrivateIpStackCreate{
		Value: &oxide.PrivateIpStackCreateV4{
			Value: newIPStackCreateV4(model.IPConfig.V4),
		},
	}
}

func newIPStackCreateV4(stack *IPConfigV4ResourceModel) oxide.PrivateIpv4StackCreate {
	ip := stack.IP.ValueString()

	if ip == string(oxide.Ipv4AssignmentTypeAuto) {
		return oxide.PrivateIpv4StackCreate{
			Ip: oxide.Ipv4Assignment{
				Value: &oxide.Ipv4AssignmentAuto{},
			},
		}
	}

	return oxide.PrivateIpv4StackCreate{
		Ip: oxide.Ipv4Assignment{
			Value: &oxide.Ipv4AssignmentExplicit{Value: ip},
		},
	}
}

func newIPStackCreateV6(stack *IPConfigV6ResourceModel) oxide.PrivateIpv6StackCreate {
	ip := stack.IP.ValueString()

	if ip == string(oxide.Ipv6AssignmentTypeAuto) {
		return oxide.PrivateIpv6StackCreate{
			Ip: oxide.Ipv6Assignment{
				Value: &oxide.Ipv6AssignmentAuto{},
			},
		}
	}

	return oxide.PrivateIpv6StackCreate{
		Ip: oxide.Ipv6Assignment{
			Value: &oxide.Ipv6AssignmentExplicit{Value: ip},
		},
	}
}

func newIPStackCreateDualStack(
	stackV4 *IPConfigV4ResourceModel,
	stackV6 *IPConfigV6ResourceModel,
) oxide.PrivateIpStackCreateDualStackValue {
	return oxide.PrivateIpStackCreateDualStackValue{
		V4: newIPStackCreateV4(stackV4),
		V6: newIPStackCreateV6(stackV6),
	}
}

func createNICs(
	ctx context.Context,
	client *oxide.Client,
	models []NICResourceModel,
	instanceID string,
) diag.Diagnostics {
	for _, model := range models {
		names, diags := retrieveVPCandSubnetNames(ctx, client, model.VPCID.ValueString(),
			model.SubnetID.ValueString())
		diags.Append(diags...)
		if diags.HasError() {
			return diags
		}

		params := oxide.InstanceNetworkInterfaceCreateParams{
			Instance: oxide.NameOrId(instanceID),
			Body: &oxide.InstanceNetworkInterfaceCreate{
				Description: model.Description.ValueString(),
				Name:        oxide.Name(model.Name.ValueString()),
				SubnetName:  oxide.Name(names.subnet),
				VpcName:     oxide.Name(names.vpc),
				IpConfig:    newIPStackCreate(model),
			},
		}

		nic, err := client.InstanceNetworkInterfaceCreate(ctx, params)
		if err != nil {
			diags.AddError(
				"Error creating instance network interface",
				"API error: "+err.Error(),
			)
			return diags
		}
		tflog.Trace(ctx, fmt.Sprintf("created instance network interface with ID: %v", nic.Id),
			map[string]any{"success": true})
	}

	return nil
}

func deleteNICs(
	ctx context.Context,
	client *oxide.Client,
	models []AttachedNICResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics

	// The API doesn't allow deleting the primary network interface
	// while other interfaces are still attached, so leave it for last.
	slices.SortStableFunc(models, func(a, b AttachedNICResourceModel) int {
		if a.Primary.ValueBool() && !b.Primary.ValueBool() {
			return 1
		} else if !a.Primary.ValueBool() && b.Primary.ValueBool() {
			return -1
		}
		return 0
	})

	for _, model := range models {
		params := oxide.InstanceNetworkInterfaceDeleteParams{
			Interface: oxide.NameOrId(model.ID.ValueString()),
		}
		if err := client.InstanceNetworkInterfaceDelete(ctx, params); err != nil {
			if !errors.Is(err, oxide.ErrHTTP404) {
				diags.AddError(
					"Error deleting instance network interface:",
					"API error: "+err.Error(),
				)
				// TODO: Should this be a return or a continue?
				return diags
			}
		}
		tflog.Trace(
			ctx,
			fmt.Sprintf("deleted instance network interface with ID: %v", model.ID.ValueString()),
			map[string]any{"success": true},
		)
	}

	return nil
}

// attachExternalIPs attaches the external IPs that are present in the plan but
// are not in the state.
func attachExternalIPs(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
	state *ExternalIPResourceModel,
	plan *ExternalIPResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics

	diags.Append(attachEphemeralIPs(ctx, client, instanceID, state, plan)...)
	diags.Append(attachFloatingIPs(ctx, client, instanceID, state, plan)...)

	return diags
}

// attachEphemeralIPs attaches the external ephemeral IPs that are present in
// the plan but are not in the state.
func attachEphemeralIPs(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
	state, plan *ExternalIPResourceModel,
) diag.Diagnostics {
	// No need to attach ephemeral IPs if the plan doesn't have any external IP.
	if plan == nil {
		return nil
	}

	var ipsToAttach []EphemeralIPResourceModel
	if state == nil {
		ipsToAttach = plan.Ephemeral
	} else {
		ipsToAttach = shared.SliceDiff(plan.Ephemeral, state.Ephemeral)
	}

	var diags diag.Diagnostics

	for _, ip := range ipsToAttach {
		var params oxide.InstanceEphemeralIpAttachParams

		if ipPool := ip.PoolID.ValueString(); ipPool != "" {
			params = oxide.InstanceEphemeralIpAttachParams{
				Instance: oxide.NameOrId(instanceID),
				Body: &oxide.EphemeralIpCreate{
					PoolSelector: oxide.PoolSelector{
						Value: &oxide.PoolSelectorExplicit{Pool: oxide.NameOrId(ipPool)},
					},
				},
			}
		} else {
			params = oxide.InstanceEphemeralIpAttachParams{
				Instance: oxide.NameOrId(instanceID),
				Body: &oxide.EphemeralIpCreate{
					PoolSelector: oxide.PoolSelector{
						Value: &oxide.PoolSelectorAuto{
							IpVersion: oxide.IpVersion(ip.IPVersion.ValueString()),
						},
					},
				},
			}
		}

		if _, err := client.InstanceEphemeralIpAttach(ctx, params); err != nil {
			diags.AddError(
				fmt.Sprintf("Error attaching ephemeral external IP to instance %s", instanceID),
				"API error: "+err.Error(),
			)
			continue
		}

		tflog.Trace(
			ctx,
			fmt.Sprintf("successfully attached ephemeral external IP to instance %s", instanceID),
			map[string]any{"success": true},
		)
	}

	return diags
}

// attachFloatingIPs attaches the external floating IPs that are present in the
// plan but are not in the state.
func attachFloatingIPs(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
	state, plan *ExternalIPResourceModel,
) diag.Diagnostics {
	// No need to attach floating IPs if the plan doesn't have any external IP.
	if plan == nil {
		return nil
	}

	var ipsToAttach []FloatingIPResourceModel
	if state == nil {
		ipsToAttach = plan.Floating
	} else {
		ipsToAttach = shared.SliceDiff(plan.Floating, state.Floating)
	}

	var diags diag.Diagnostics

	for _, ip := range ipsToAttach {
		params := oxide.FloatingIpAttachParams{
			FloatingIp: oxide.NameOrId(ip.ID.ValueString()),
			Body: &oxide.FloatingIpAttach{
				Kind:   oxide.FloatingIpParentKindInstance,
				Parent: oxide.NameOrId(instanceID),
			},
		}

		if _, err := client.FloatingIpAttach(ctx, params); err != nil {
			diags.AddError(
				fmt.Sprintf("Error attaching floating external IP with ID %s", ip.ID.ValueString()),
				"API error: "+err.Error(),
			)

			return diags
		}

		tflog.Trace(
			ctx,
			fmt.Sprintf(
				"successfully attached floating external IP with ID %s",
				ip.ID.ValueString(),
			),
			map[string]any{"success": true},
		)
	}

	return nil
}

// detachExternalIPs detaches the external IPs that are present in state but
// not in the plan.
func detachExternalIPs(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
	state *ExternalIPResourceModel,
	plan *ExternalIPResourceModel,
) diag.Diagnostics {
	var diags diag.Diagnostics

	diags.Append(detachEphemeralIPs(ctx, client, instanceID, state, plan)...)
	diags.Append(detachFloatingIPs(ctx, client, state, plan)...)

	return diags
}

// detachEphemeralIPs detaches the external ephemeral IPs that are present in
// state but not in the plan.
func detachEphemeralIPs(
	ctx context.Context,
	client *oxide.Client,
	instanceID string,
	state, plan *ExternalIPResourceModel,
) diag.Diagnostics {
	// No need to detach ephemeral IPs if the state doesn't have any external IP.
	if state == nil {
		return nil
	}

	var ipsToDetach []EphemeralIPResourceModel
	if plan == nil {
		ipsToDetach = state.Ephemeral
	} else {
		ipsToDetach = shared.SliceDiff(state.Ephemeral, plan.Ephemeral)
	}

	var diags diag.Diagnostics

	for _, ip := range ipsToDetach {
		params := oxide.InstanceEphemeralIpDetachParams{
			Instance:  oxide.NameOrId(instanceID),
			IpVersion: oxide.IpVersion(ip.IPVersion.ValueString()),
		}

		if err := client.InstanceEphemeralIpDetach(ctx, params); err != nil {
			diags.AddError(
				fmt.Sprintf(
					"Error detaching ephemeral external IP%s from instance %s",
					ip.IPVersion.ValueString(),
					instanceID,
				),
				"API error: "+err.Error(),
			)
			continue
		}

		tflog.Trace(
			ctx,
			fmt.Sprintf(
				"successfully detached ephemeral external IP%s from instance %s",
				ip.IPVersion.ValueString(),
				instanceID,
			),
			map[string]any{"success": true},
		)
	}

	return diags
}

// detachFloatingIPs detaches the external floating IPs that are present in
// state but not in the plan.
func detachFloatingIPs(
	ctx context.Context,
	client *oxide.Client,
	state, plan *ExternalIPResourceModel,
) diag.Diagnostics {
	// No need to detach floating IPs if the state doesn't have any external IP.
	if state == nil {
		return nil
	}

	var ipsToDetach []FloatingIPResourceModel
	if plan == nil {
		ipsToDetach = state.Floating
	} else {
		ipsToDetach = shared.SliceDiff(state.Floating, plan.Floating)
	}

	var diags diag.Diagnostics

	for _, ip := range ipsToDetach {
		params := oxide.FloatingIpDetachParams{
			FloatingIp: oxide.NameOrId(ip.ID.ValueString()),
		}

		if _, err := client.FloatingIpDetach(ctx, params); err != nil {
			diags.AddError(
				fmt.Sprintf("Error detaching floating external IP with ID %s", ip.ID.ValueString()),
				"API error: "+err.Error(),
			)
			continue
		}

		tflog.Trace(
			ctx,
			fmt.Sprintf(
				"successfully detached floating external IP with ID %s",
				ip.ID.ValueString(),
			),
			map[string]any{"success": true},
		)
	}

	return diags
}

func attachDisks(
	ctx context.Context,
	client *oxide.Client,
	disks []attr.Value,
	instanceID string,
) diag.Diagnostics {
	var diags diag.Diagnostics

	for _, v := range disks {
		diskID, err := strconv.Unquote(v.String())
		if err != nil {
			diags.AddError(
				"Error attaching disk",
				"Disk ID parse error: "+err.Error(),
			)
			return diags
		}

		params := oxide.InstanceDiskAttachParams{
			Instance: oxide.NameOrId(instanceID),
			Body: &oxide.DiskPath{
				Disk: oxide.NameOrId(diskID),
			},
		}
		_, err = client.InstanceDiskAttach(ctx, params)
		if err != nil {
			diags.AddError(
				"Error attaching disk",
				"API error: "+err.Error(),
			)
			// TODO: Should this return here or should I continue trying to attach the other disks?
			return diags
		}
		tflog.Trace(
			ctx,
			fmt.Sprintf("attached disk with ID: %v", v),
			map[string]any{"success": true},
		)
	}

	return nil
}

func detachDisks(
	ctx context.Context,
	client *oxide.Client,
	disks []attr.Value,
	instanceID string,
) diag.Diagnostics {
	var diags diag.Diagnostics

	for _, v := range disks {
		diskID, err := strconv.Unquote(v.String())
		if err != nil {
			diags.AddError(
				"Error detaching disk",
				"Disk ID parse error: "+err.Error(),
			)
			return diags
		}

		params := oxide.InstanceDiskDetachParams{
			Instance: oxide.NameOrId(instanceID),
			Body: &oxide.DiskPath{
				Disk: oxide.NameOrId(diskID),
			},
		}
		_, err = client.InstanceDiskDetach(ctx, params)
		if err != nil {
			diags.AddError(
				"Error detaching disk",
				"API error: "+err.Error(),
			)
			// TODO: Should this return here or should I continue trying to detach the other disks?
			return diags
		}
		tflog.Trace(
			ctx,
			fmt.Sprintf("detached disk with ID: %v", v),
			map[string]any{"success": true},
		)
	}

	return nil
}

func addAntiAffinityGroups(
	ctx context.Context,
	client *oxide.Client,
	groups []attr.Value,
	instanceID string,
) diag.Diagnostics {
	var diags diag.Diagnostics

	for _, v := range groups {
		id, err := strconv.Unquote(v.String())
		if err != nil {
			diags.AddError(
				"Error adding anti-affinity group to instance",
				"anti-affinity group ID parse error: "+err.Error(),
			)
			return diags
		}

		params := oxide.AntiAffinityGroupMemberInstanceAddParams{
			Instance:          oxide.NameOrId(instanceID),
			AntiAffinityGroup: oxide.NameOrId(id),
		}
		_, err = client.AntiAffinityGroupMemberInstanceAdd(ctx, params)
		if err != nil {
			diags.AddError(
				"Error adding anti-affinity group to instance",
				"API error: "+err.Error(),
			)
			return diags
		}
		tflog.Trace(
			ctx,
			fmt.Sprintf(
				"added anti-affinity group with ID: %v to instance with ID: %v",
				id,
				instanceID,
			),
			map[string]any{"success": true},
		)
	}

	return nil
}

func removeAntiAffinityGroups(
	ctx context.Context,
	client *oxide.Client,
	groups []attr.Value,
	instanceID string,
) diag.Diagnostics {
	var diags diag.Diagnostics

	for _, v := range groups {
		id, err := strconv.Unquote(v.String())
		if err != nil {
			diags.AddError(
				"Error removing anti-affinity group from instance",
				"anti-affinity group ID parse error: "+err.Error(),
			)
			return diags
		}

		params := oxide.AntiAffinityGroupMemberInstanceDeleteParams{
			Instance:          oxide.NameOrId(instanceID),
			AntiAffinityGroup: oxide.NameOrId(id),
		}
		err = client.AntiAffinityGroupMemberInstanceDelete(ctx, params)
		if err != nil {
			// If the anti-affinity group doesn't exist anymore, it means
			// the instance isn't part of it. We can just return.
			if errors.Is(err, oxide.ErrHTTP404) {
				return nil
			}
			diags.AddError(
				"Error removing anti-affinity group from instance",
				"API error: "+err.Error(),
			)
			return diags
		}
		tflog.Trace(
			ctx,
			fmt.Sprintf(
				"removed anti-affinity group with ID %v to instance with ID %v",
				id,
				instanceID,
			),
			map[string]any{"success": true},
		)
	}

	return nil
}

func attrValueSliceContains(s []attr.Value, str string) (bool, error) {
	for _, a := range s {
		v, err := strconv.Unquote(a.String())
		if err != nil {
			return false, err
		}
		if v == str {
			return true, nil
		}
	}
	return false, nil
}

var _ validator.String = ipConfigValidator{}

// ipConfigValidator validates that a string is a valid IP configuration.
type ipConfigValidator struct {
	ipVersion oxide.IpVersion
}

func (v ipConfigValidator) Description(ctx context.Context) string {
	return v.MarkdownDescription(ctx)
}

func (v ipConfigValidator) MarkdownDescription(_ context.Context) string {
	return fmt.Sprintf("value must be a valid IP%s address or `auto`.", v.ipVersion)
}

func (v ipConfigValidator) ValidateString(
	_ context.Context,
	req validator.StringRequest,
	res *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	var valid bool
	value := req.ConfigValue.ValueString()

	switch v.ipVersion {
	case oxide.IpVersionV4:
		valid = (value == string(oxide.Ipv4AssignmentTypeAuto) ||
			shared.IsIPv4(req.ConfigValue.ValueString()))

	case oxide.IpVersionV6:
		valid = (value == string(oxide.Ipv6AssignmentTypeAuto) ||
			shared.IsIPv6(req.ConfigValue.ValueString()))
	}

	if !valid {
		res.Diagnostics.AddAttributeError(
			req.Path,
			fmt.Sprintf("Invalid IP%s configuration", v.ipVersion),
			fmt.Sprintf(`Attribute %s must be an IP%s address or "auto".`, req.Path, v.ipVersion),
		)
	}
}

// instanceIPConfigValidator is a custom validator that validates the ip_config
// attribute of network_interfaces.
type instanceIPConfigValidator struct{}

var _ validator.Object = instanceIPConfigValidator{}

func (v instanceIPConfigValidator) Description(ctx context.Context) string {
	return v.MarkdownDescription(ctx)
}

func (v instanceIPConfigValidator) MarkdownDescription(_ context.Context) string {
	return ""
}

func (f instanceIPConfigValidator) ValidateObject(
	ctx context.Context,
	req validator.ObjectRequest,
	resp *validator.ObjectResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	var ipConfig *IPConfigResourceModel
	diags := req.ConfigValue.As(ctx, &ipConfig, basetypes.ObjectAsOptions{
		UnhandledNullAsEmpty:    true,
		UnhandledUnknownAsEmpty: true,
	})
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if ipConfig.V4 == nil && ipConfig.V6 == nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid network interface IP configuration",
			"At least one of v4 or v6 must be defined.",
		)
		return
	}
}

// Ensure the concrete validator satisfies the [validator.Set] interface.
var _ validator.Object = instanceExternalIPValidator{}

// instanceExternalIPValidator is a custom validator that validates the
// external_ips attribute on an oxide_instance resource.
type instanceExternalIPValidator struct{}

// Description returns the validation description in plain text formatting.
func (f instanceExternalIPValidator) Description(ctx context.Context) string {
	return f.MarkdownDescription(ctx)
}

// MarkdownDescription returns the validation description in Markdown formatting.
func (f instanceExternalIPValidator) MarkdownDescription(context.Context) string {
	return "cannot have more than one ephemeral external ip"
}

func (f instanceExternalIPValidator) ValidateObject(
	ctx context.Context,
	req validator.ObjectRequest,
	resp *validator.ObjectResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	var externalIPs *ExternalIPResourceModel
	diags := req.ConfigValue.As(ctx, &externalIPs, basetypes.ObjectAsOptions{
		UnhandledNullAsEmpty:    true,
		UnhandledUnknownAsEmpty: true,
	})
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if externalIPs.Empty() {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid external IP configuration",
			"At least one ephemeral or floating IP must be defined.",
		)
		return
	}
}

// ModifyPlanForHostnameDeprecation modifies the plan to support the
// deprecation of `host_name` in favor of `hostname`. This must be
// added to both the deprecated `host_name` attribute and the new
// `hostname` attribute. This function is responsible for setting
// [stringplanmodifier.RequiresReplaceIfFuncResponse.RequiresReplace] to `true`
// when it's deemed the user is actually changing the hostname value in the
// configuration or `false` when the user is just updating their configuration
// to comply with the deprecation.
func ModifyPlanForHostnameDeprecation(
	ctx context.Context,
	req planmodifier.StringRequest,
	resp *stringplanmodifier.RequiresReplaceIfFuncResponse,
) {
	// Check which attribute this modifier function is being called on as the logic
	// is vice versa for `host_name` and `hostname`.
	switch attribute := req.Path.String(); attribute {
	case "hostname":
		var hostnameDeprecated types.String
		diags := req.Config.GetAttribute(ctx, path.Root("host_name"), &hostnameDeprecated)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		// The deprecated `host_name` attribute has a value. We do not need to replace
		// the resource just because the new `hostname` attribute doesn't have a value.
		if !hostnameDeprecated.IsNull() && !hostnameDeprecated.IsUnknown() {
			return
		}
	case "host_name":
		var hostname types.String
		diags := req.Plan.GetAttribute(ctx, path.Root("hostname"), &hostname)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		// The new `hostname` attribute has a value. We do not need to replace the
		// resource just because the deprecated `host_name` attribute doesn't have
		// a value.
		if !hostname.IsUnknown() && !hostname.IsNull() {
			return
		}
	default:
		resp.Diagnostics.AddAttributeError(
			req.Path,
			fmt.Sprintf("Invalid plan modifier for attribute %s", attribute),
			"ModifyPlanForHostnameDeprecation can only be used for instance hostname attributes.",
		)
	}

	// If we've reached this point, it's because the actual value of either
	// `host_name` or `hostname` was modified, which must result in the resource
	// being replaced.
	resp.RequiresReplace = true
}
