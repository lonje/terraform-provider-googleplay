// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/api/androidpublisher/v3"
	"google.golang.org/api/googleapi"

	"github.com/MathGaps/terraform-provider-googleplay/internal/play"
)

var (
	_ resource.Resource                   = &listingImagesResource{}
	_ resource.ResourceWithConfigure      = &listingImagesResource{}
	_ resource.ResourceWithImportState    = &listingImagesResource{}
	_ resource.ResourceWithValidateConfig = &listingImagesResource{}
	_ resource.ResourceWithModifyPlan     = &listingImagesResource{}
)

// imageCount is how many images of a type a configuration may give.
type imageCount struct{ min, max int }

// listingImageTypes are the API's image types and the counts Google Play
// documents for them: two to eight phone screenshots, up to eight of each
// other kind of screenshot, and exactly one of each graphic. A configuration
// gives at least one image: no images at all is a destroyed resource.
var listingImageTypes = map[string]imageCount{
	"phoneScreenshots":     {2, 8},
	"sevenInchScreenshots": {1, 8},
	"tenInchScreenshots":   {1, 8},
	"tvScreenshots":        {1, 8},
	"wearScreenshots":      {1, 8},
	"icon":                 {1, 1},
	"featureGraphic":       {1, 1},
	"promoGraphic":         {1, 1},
	"tvBanner":             {1, 1},
}

// A SHA-256 as filesha256 writes it.
var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// NewListingImagesResource returns the googleplay_listing_images resource.
func NewListingImagesResource() resource.Resource {
	return &listingImagesResource{}
}

type listingImagesResource struct {
	client *play.Client
}

type listingImagesModel struct {
	ID          types.String `tfsdk:"id"`
	PackageName types.String `tfsdk:"package_name"`
	Language    types.String `tfsdk:"language"`
	ImageType   types.String `tfsdk:"image_type"`
	Images      types.List   `tfsdk:"images"`
	IDs         types.List   `tfsdk:"ids"`
	URLs        types.List   `tfsdk:"urls"`
	StoreSHA256 types.List   `tfsdk:"store_sha256"`
}

type listingImageModel struct {
	File   types.String `tfsdk:"file"`
	SHA256 types.String `tfsdk:"sha256"`
}

var listingImageType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"file":   types.StringType,
	"sha256": types.StringType,
}}

func (r *listingImagesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_listing_images"
}

func (r *listingImagesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	imageTypes := slices.Sorted(maps.Keys(listingImageTypes))

	resp.Schema = schema.Schema{
		MarkdownDescription: "The graphics or screenshots of one image type in the store listing of one language, " +
			"in order: for example the phone screenshots of `en-US`, or its feature graphic.\n\n" +
			"Each image is a local PNG or JPEG file and its SHA-256, which the configuration passes as " +
			"`filesha256(file)`: Terraform does not read files during a plan, so the hash is what makes a " +
			"changed file change the plan. The resource compares the hashes, in order, with the `sha256` " +
			"Google Play reports for each image it holds, which is the SHA-256 of the file as uploaded. When " +
			"they are the same, nothing is uploaded: creating the resource over images Play already has, or " +
			"changing only a file's path, opens no edit. When any image or the order differs, every image of " +
			"the type is deleted and the configured ones are uploaded in order, all in one edit that is then " +
			"committed: a change costs one edit, however many images it uploads. Images changed in Play " +
			"Console show as a difference in the next plan.\n\n" +
			"Destroying the resource deletes every image of the type in that language.\n\n" +
			"-> **Hashes Google Play reports differently.** Should Google Play report a hash for an uploaded " +
			"image that is not the file's, the apply warns, the hashes Play reported are kept in `store_sha256` " +
			"and later reads compare Play's images with those, so the change does not reappear in every plan.\n\n" +
			"-> **Changes that cannot be sent for review automatically.** When Google Play refuses to send an " +
			"app's changes for review automatically, as for an app with managed publishing, the commit is " +
			"repeated with `changesNotSentForReview`: the change is saved, and is sent for review from Play " +
			"Console's Publishing overview.\n\n" +
			"-> **Import.** Imported images have an empty `file`, since Play cannot say which local file an " +
			"image came from. The first plan after an import therefore shows the file paths being set; when " +
			"the hashes match, applying it records them and calls Google Play for nothing.\n\n" +
			editQuotaDescription,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "`{package_name}/{language}/{image_type}`.",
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
					"for example `en-US`, `ru-RU`, `uk` or `es-419`. Changing it replaces the resource.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(listingLanguagePattern, "must be a language code such as en-US, uk or es-419"),
				},
			},
			"image_type": schema.StringAttribute{
				MarkdownDescription: "The kind of image: one of " + oneOfDescription(imageTypes...) + ". " +
					"`phoneScreenshots` takes 2 to 8 images, the other screenshots 1 to 8, and `icon`, " +
					"`featureGraphic`, `promoGraphic` and `tvBanner` exactly one. Changing it replaces the resource.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.OneOf(imageTypes...)},
			},
			"images": schema.ListNestedAttribute{
				MarkdownDescription: "The images, in the order the store shows them.",
				Required:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"file": schema.StringAttribute{
							MarkdownDescription: "The path of a PNG or JPEG file, read when the images are uploaded. " +
								"The content type is taken from the file's first bytes, not its name. Empty after " +
								"an import.",
							Required: true,
						},
						"sha256": schema.StringAttribute{
							MarkdownDescription: "The SHA-256 of the file in lower-case hex: pass " +
								"`filesha256(file)`. An upload is refused when the file no longer has this hash.",
							Required: true,
							Validators: []validator.String{
								stringvalidator.RegexMatches(sha256Pattern, "must be the lower-case hex SHA-256 of the file, as filesha256 gives it"),
							},
						},
					},
				},
			},
			"ids": schema.ListAttribute{
				MarkdownDescription: "The id Google Play gave each image, in order.",
				Computed:            true,
				ElementType:         types.StringType,
			},
			"urls": schema.ListAttribute{
				MarkdownDescription: "A web address serving a preview of each image, in order.",
				Computed:            true,
				ElementType:         types.StringType,
			},
			"store_sha256": schema.ListAttribute{
				MarkdownDescription: "The SHA-256 Google Play reports for each image, in order, in lower-case hex. " +
					"It is the same as the configured `sha256` unless Play reported another hash for an upload.",
				Computed:    true,
				ElementType: types.StringType,
			},
		},
	}
}

func (r *listingImagesResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

// ValidateConfig checks the number of images against the limits of the type.
func (r *listingImagesResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config listingImagesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.ImageType.IsUnknown() || config.ImageType.IsNull() ||
		config.Images.IsUnknown() || config.Images.IsNull() {
		return
	}

	imageType := config.ImageType.ValueString()
	limits, ok := listingImageTypes[imageType]
	if !ok {
		return // The attribute's own validator reports it.
	}

	n := len(config.Images.Elements())
	switch {
	case limits.min == limits.max && n != limits.min:
		resp.Diagnostics.AddAttributeError(path.Root("images"), "Wrong number of images",
			fmt.Sprintf("Google Play takes exactly %d image of type %s; %d are configured.", limits.min, imageType, n))
	case n < limits.min || n > limits.max:
		resp.Diagnostics.AddAttributeError(path.Root("images"), "Wrong number of images",
			fmt.Sprintf("Google Play takes %d to %d images of type %s; %d are configured.", limits.min, limits.max, imageType, n))
	}
}

// ModifyPlan keeps the images' ids, addresses and hashes known when the
// configured hashes and their order are those in state, as when only a file's
// path changed: nothing is uploaded then.
func (r *listingImagesResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state listingImagesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	planned, ok := imageHashes(ctx, plan.Images, &resp.Diagnostics)
	if !ok {
		return
	}
	stored, ok := imageHashes(ctx, state.Images, &resp.Diagnostics)
	if !ok || !slices.Equal(planned, stored) {
		return
	}

	plan.IDs, plan.URLs, plan.StoreSHA256 = state.IDs, state.URLs, state.StoreSHA256
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// imageHashes returns the configured hashes of a list of images in order, and
// false when the list or one of the hashes is not known.
func imageHashes(ctx context.Context, list types.List, diags *diag.Diagnostics) ([]string, bool) {
	if list.IsNull() || list.IsUnknown() {
		return nil, false
	}

	var images []listingImageModel
	diags.Append(list.ElementsAs(ctx, &images, false)...)
	if diags.HasError() {
		return nil, false
	}

	hashes := make([]string, len(images))
	for i, image := range images {
		if image.SHA256.IsUnknown() || image.SHA256.IsNull() {
			return nil, false
		}
		hashes[i] = image.SHA256.ValueString()
	}

	return hashes, true
}

// imageUpload is one configured image read from its file.
type imageUpload struct {
	file        string
	sha256      string
	content     []byte
	contentType string
}

// loadImages reads the configured files and checks each against its hash.
// It is done before an edit is opened, so a missing or changed file costs no
// edit.
func loadImages(ctx context.Context, list types.List, diags *diag.Diagnostics) []imageUpload {
	var images []listingImageModel
	diags.Append(list.ElementsAs(ctx, &images, false)...)
	if diags.HasError() {
		return nil
	}

	uploads := make([]imageUpload, 0, len(images))
	for i, image := range images {
		at := path.Root("images").AtListIndex(i).AtName("file")
		file := image.File.ValueString()
		content, err := os.ReadFile(file)
		if err != nil {
			diags.AddAttributeError(at, "Unable to read the image", err.Error())

			continue
		}
		sum := sha256.Sum256(content)
		if got, want := hex.EncodeToString(sum[:]), image.SHA256.ValueString(); got != want {
			diags.AddAttributeError(at, "The image file has changed",
				fmt.Sprintf("%s has SHA-256 %s, but the configuration gives %s. Pass filesha256 of the file as "+
					"sha256, and plan again if the file changed after the plan.", file, got, want))

			continue
		}
		contentType, err := play.ImageContentType(content)
		if err != nil {
			diags.AddAttributeError(at, "Unsupported image", fmt.Sprintf("%s: %v.", file, err))

			continue
		}
		uploads = append(uploads, imageUpload{file, image.SHA256.ValueString(), content, contentType})
	}

	return uploads
}

// listImages returns the images of the model's language and type, read in the
// app's shared read edit.
func (r *listingImagesResource) listImages(ctx context.Context, m *listingImagesModel) ([]*androidpublisher.Image, error) {
	packageName, language, imageType := m.PackageName.ValueString(), m.Language.ValueString(), m.ImageType.ValueString()

	var images []*androidpublisher.Image
	err := r.client.ReadEdit(ctx, packageName, func(editID string) error {
		list, err := r.client.Service.Edits.Images.List(packageName, editID, language, imageType).Context(ctx).Do()
		if err != nil {
			return err
		}
		images = list.Images

		return nil
	})

	return images, err
}

// replace deletes every image of the plan's language and type and uploads the
// configured ones in order, in one committed edit. It returns the images Play
// reported for the uploads, in order.
func (r *listingImagesResource) replace(ctx context.Context, plan *listingImagesModel, uploads []imageUpload) ([]*androidpublisher.Image, error) {
	packageName, language, imageType := plan.PackageName.ValueString(), plan.Language.ValueString(), plan.ImageType.ValueString()

	var uploaded []*androidpublisher.Image
	err := r.client.CommitEdit(ctx, packageName, func(editID string) error {
		uploaded = nil
		if _, err := r.client.Service.Edits.Images.Deleteall(packageName, editID, language, imageType).Context(ctx).Do(); err != nil {
			return err
		}
		for _, upload := range uploads {
			resp, err := r.client.Service.Edits.Images.Upload(packageName, editID, language, imageType).
				Media(bytes.NewReader(upload.content), googleapi.ContentType(upload.contentType)).
				Context(ctx).Do()
			if err != nil {
				return fmt.Errorf("uploading %s: %w", upload.file, err)
			}
			if resp.Image == nil {
				return fmt.Errorf("uploading %s: Google Play described no image", upload.file)
			}
			uploaded = append(uploaded, resp.Image)
		}

		return nil
	})

	return uploaded, err
}

// write makes the store hold the planned images: nothing when it holds them
// already (stored are their configured hashes in order, or nil to read them
// from Play), otherwise a replace. It fills in the plan's computed attributes.
func (r *listingImagesResource) write(ctx context.Context, plan *listingImagesModel, stored []string, prior *listingImagesModel, diags *diag.Diagnostics) {
	plan.ID = types.StringValue(plan.PackageName.ValueString() + "/" + plan.Language.ValueString() + "/" +
		plan.ImageType.ValueString())

	planned, ok := imageHashes(ctx, plan.Images, diags)
	if !ok {
		diags.AddError("Unknown images", "The images are not known at apply time. This is a bug in the provider.")

		return
	}

	if prior != nil && slices.Equal(planned, stored) {
		plan.IDs, plan.URLs, plan.StoreSHA256 = prior.IDs, prior.URLs, prior.StoreSHA256

		return
	}

	if prior == nil {
		// Creating over images Play already has takes them over as they are.
		current, err := r.listImages(ctx, plan)
		if err != nil && !play.IsNotFound(err) {
			addAPIError(diags, "Unable to read the listing images", err)

			return
		}
		if slices.Equal(planned, storeHashes(current)) {
			setStoreImages(plan, current)

			return
		}
	}

	uploads := loadImages(ctx, plan.Images, diags)
	if diags.HasError() {
		return
	}

	uploaded, err := r.replace(ctx, plan, uploads)
	if err != nil {
		addAPIError(diags, "Unable to upload the listing images", err)

		return
	}

	for i, image := range uploaded {
		if got := play.NormalizeSHA256(image.Sha256); got != uploads[i].sha256 {
			diags.AddAttributeWarning(path.Root("images").AtListIndex(i), "Google Play reports another hash",
				fmt.Sprintf("Google Play reports SHA-256 %q for %s, whose SHA-256 is %s. The reported hash is kept "+
					"in store_sha256, and later reads compare the store's images with it.", got, uploads[i].file,
					uploads[i].sha256))
		}
	}
	setStoreImages(plan, uploaded)
}

// storeHashes returns the hashes Play reports for images, normalized, in
// order.
func storeHashes(images []*androidpublisher.Image) []string {
	hashes := make([]string, len(images))
	for i, image := range images {
		hashes[i] = play.NormalizeSHA256(image.Sha256)
	}

	return hashes
}

// setStoreImages sets the computed attributes from the images Play holds.
func setStoreImages(m *listingImagesModel, images []*androidpublisher.Image) {
	ids := make([]attr.Value, len(images))
	urls := make([]attr.Value, len(images))
	hashes := make([]attr.Value, len(images))
	for i, image := range images {
		ids[i] = types.StringValue(image.Id)
		urls[i] = types.StringValue(image.Url)
		hashes[i] = types.StringValue(play.NormalizeSHA256(image.Sha256))
	}
	m.IDs = types.ListValueMust(types.StringType, ids)
	m.URLs = types.ListValueMust(types.StringType, urls)
	m.StoreSHA256 = types.ListValueMust(types.StringType, hashes)
}

func (r *listingImagesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan listingImagesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	r.write(ctx, &plan, nil, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *listingImagesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state listingImagesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	current, err := r.listImages(ctx, &state)
	if play.IsNotFound(err) {
		resp.State.RemoveResource(ctx)

		return
	}
	if err != nil {
		addAPIError(&resp.Diagnostics, "Unable to read the listing images", err)

		return
	}

	state.ID = types.StringValue(state.PackageName.ValueString() + "/" + state.Language.ValueString() + "/" +
		state.ImageType.ValueString())
	state.Images = r.flattenImages(ctx, storeHashes(current), &state, &resp.Diagnostics)
	setStoreImages(&state, current)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// flattenImages turns the hashes Play reports into the images attribute. When
// they are the ones recorded at the last write, the prior images stand.
// Otherwise each image Play holds is described by the configured file and hash
// it was uploaded from, found through the recorded hashes or the configured
// ones, or by Play's hash and an empty file when it is not one the
// configuration gave (it was uploaded in Play Console, or imported).
func (r *listingImagesResource) flattenImages(ctx context.Context, current []string, prior *listingImagesModel, diags *diag.Diagnostics) types.List {
	var priorImages []listingImageModel
	if !prior.Images.IsNull() && !prior.Images.IsUnknown() {
		diags.Append(prior.Images.ElementsAs(ctx, &priorImages, false)...)
	}
	recorded := stringsFromList(ctx, prior.StoreSHA256, diags)

	if len(priorImages) > 0 && slices.Equal(current, recorded) {
		return prior.Images
	}

	byStoreHash := map[string]listingImageModel{}
	for _, image := range priorImages {
		byStoreHash[image.SHA256.ValueString()] = image
	}
	if len(recorded) == len(priorImages) {
		for i, hash := range recorded {
			byStoreHash[hash] = priorImages[i]
		}
	}

	images := make([]attr.Value, len(current))
	for i, hash := range current {
		image, ok := byStoreHash[hash]
		if !ok {
			image = listingImageModel{File: types.StringValue(""), SHA256: types.StringValue(hash)}
		}
		value, d := types.ObjectValueFrom(ctx, listingImageType.AttrTypes, image)
		diags.Append(d...)
		images[i] = value
	}

	list, d := types.ListValue(listingImageType, images)
	diags.Append(d...)

	return list
}

func (r *listingImagesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state listingImagesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	stored, _ := imageHashes(ctx, state.Images, &resp.Diagnostics)
	r.write(ctx, &plan, stored, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *listingImagesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state listingImagesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	packageName, language, imageType := state.PackageName.ValueString(), state.Language.ValueString(), state.ImageType.ValueString()

	err := r.client.CommitEdit(ctx, packageName, func(editID string) error {
		_, err := r.client.Service.Edits.Images.Deleteall(packageName, editID, language, imageType).Context(ctx).Do()

		return err
	})
	// Images deleted already, or a listing gone with them, are what was asked
	// for.
	if err != nil && !play.IsNotFound(err) {
		addAPIError(&resp.Diagnostics, "Unable to delete the listing images", err)
	}
}

func (r *listingImagesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := splitImportID(req.ID, "package_name", "language", "image_type")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", err.Error())

		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("package_name"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("language"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("image_type"), parts[2])...)
}
