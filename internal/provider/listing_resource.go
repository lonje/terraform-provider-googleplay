// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/api/androidpublisher/v3"

	"github.com/MathGaps/terraform-provider-googleplay/internal/play"
)

var (
	_ resource.Resource                = &listingResource{}
	_ resource.ResourceWithConfigure   = &listingResource{}
	_ resource.ResourceWithImportState = &listingResource{}
)

// The most characters, not bytes, Google Play takes in each listing text.
const (
	listingTitleMax            = 30
	listingShortDescriptionMax = 80
	listingFullDescriptionMax  = 4000
)

var (
	// A language code as Google Play writes it: a BCP-47 tag such as en-US,
	// uk, iw-IL or es-419. It is one path segment of the API's URLs and half
	// of an import id.
	listingLanguagePattern = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	// A video is a web address; Google Play takes YouTube's.
	listingVideoPattern = regexp.MustCompile(`^(https?://\S+)?$`)
)

// NewListingResource returns the googleplay_listing resource.
func NewListingResource() resource.Resource {
	return &listingResource{}
}

type listingResource struct {
	client *play.Client
}

type listingModel struct {
	ID               types.String `tfsdk:"id"`
	PackageName      types.String `tfsdk:"package_name"`
	Language         types.String `tfsdk:"language"`
	Title            types.String `tfsdk:"title"`
	ShortDescription types.String `tfsdk:"short_description"`
	FullDescription  types.String `tfsdk:"full_description"`
	Video            types.String `tfsdk:"video"`
}

func (r *listingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_listing"
}

func (r *listingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The store listing of an app in one language: its title, short and full descriptions " +
			"and promotional video.\n\n" +
			"Every change is written in an edit of the app and committed at once. Creating the listing of a " +
			"language that already has one takes it over and replaces its texts with the configured ones, so no " +
			"import is needed first. Destroying the resource deletes the listing of that language. An app keeps " +
			"a listing in its default language, so Google Play refuses to delete that one: take it out of " +
			"management with a `removed` block instead.\n\n" +
			"-> **Changes that cannot be sent for review automatically.** When Google Play refuses to send an " +
			"app's changes for review automatically, as for an app with managed publishing, the commit is " +
			"repeated with `changesNotSentForReview`: the change is saved, and is sent for review from Play " +
			"Console's Publishing overview.\n\n" +
			"Graphics and screenshots are managed by `googleplay_listing_images`.\n\n" +
			editQuotaDescription,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`{package_name}/{language}`.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"package_name": schema.StringAttribute{
				MarkdownDescription: packageNameDescription + " Changing it replaces the resource.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:          packageNameValidators(),
			},
			"language": schema.StringAttribute{
				MarkdownDescription: "The language of the listing, a BCP-47 tag written as Google Play writes it, " +
					"for example `en-US`, `ru-RU`, `uk`, `iw-IL`, `zh-CN` or `es-419`. Changing it replaces the resource.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(listingLanguagePattern, "must be a language code such as en-US, uk or es-419"),
				},
			},
			"title": schema.StringAttribute{
				MarkdownDescription: "The name of the app in this language, at most 30 characters.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.UTF8LengthBetween(1, listingTitleMax)},
			},
			"short_description": schema.StringAttribute{
				MarkdownDescription: "The short description, at most 80 characters.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.UTF8LengthBetween(1, listingShortDescriptionMax)},
			},
			"full_description": schema.StringAttribute{
				MarkdownDescription: "The full description, at most 4000 characters.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.UTF8LengthBetween(1, listingFullDescriptionMax)},
			},
			"video": schema.StringAttribute{
				MarkdownDescription: "The address of a promotional YouTube video, for example " +
					"`https://www.youtube.com/watch?v=...`. Empty, the default, means no video: a video set in " +
					"Play Console is removed.",
				Optional:   true,
				Computed:   true,
				Default:    stringdefault.StaticString(""),
				Validators: []validator.String{stringvalidator.RegexMatches(listingVideoPattern, "must be a web address, such as a YouTube video's")},
			},
		},
	}
}

func (r *listingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

// put writes the listing of the plan's language in a committed edit. The
// API's update replaces the whole listing and creates it when the language has
// none.
func (r *listingResource) put(ctx context.Context, plan *listingModel) error {
	packageName, language := plan.PackageName.ValueString(), plan.Language.ValueString()
	listing := &androidpublisher.Listing{
		Language:         language,
		Title:            plan.Title.ValueString(),
		ShortDescription: plan.ShortDescription.ValueString(),
		FullDescription:  plan.FullDescription.ValueString(),
		Video:            plan.Video.ValueString(),
		// Send an empty video rather than leave it out, so that it is removed.
		ForceSendFields: []string{"Video"},
	}

	err := r.client.CommitEdit(ctx, packageName, func(editID string) error {
		_, err := r.client.Service.Edits.Listings.Update(packageName, editID, language, listing).Context(ctx).Do()

		return err
	})
	if err != nil {
		return err
	}

	plan.ID = types.StringValue(packageName + "/" + language)

	return nil
}

func (r *listingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan listingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.put(ctx, &plan); err != nil {
		addAPIError(&resp.Diagnostics, "Unable to write the store listing", err)

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *listingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state listingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	packageName, language := state.PackageName.ValueString(), state.Language.ValueString()

	var listing *androidpublisher.Listing
	err := r.client.ReadEdit(ctx, packageName, func(editID string) error {
		var err error
		listing, err = r.client.Service.Edits.Listings.Get(packageName, editID, language).Context(ctx).Do()

		return err
	})
	if play.IsNotFound(err) {
		resp.State.RemoveResource(ctx)

		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read the store listing", err)

		return
	}

	state.ID = types.StringValue(packageName + "/" + language)
	state.Title = types.StringValue(listing.Title)
	state.ShortDescription = types.StringValue(listing.ShortDescription)
	state.FullDescription = types.StringValue(listing.FullDescription)
	state.Video = types.StringValue(listing.Video)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *listingResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan listingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.put(ctx, &plan); err != nil {
		addAPIError(&resp.Diagnostics, "Unable to write the store listing", err)

		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *listingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state listingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	packageName, language := state.PackageName.ValueString(), state.Language.ValueString()

	err := r.client.CommitEdit(ctx, packageName, func(editID string) error {
		return r.client.Service.Edits.Listings.Delete(packageName, editID, language).Context(ctx).Do()
	})
	// A listing deleted already is what was asked for.
	if err != nil && !play.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete the store listing", err)
	}
}

func (r *listingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := splitImportID(req.ID, "package_name", "language")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())

		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("package_name"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("language"), parts[1])...)
}
