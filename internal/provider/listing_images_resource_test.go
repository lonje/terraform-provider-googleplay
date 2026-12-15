// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/MathGaps/terraform-provider-googleplay/internal/fakeplay"
)

const imagesName = "googleplay_listing_images.test"

// testImages writes small PNG and JPEG files into a temporary directory and
// returns their contents by name. Only the first bytes make an image for the
// provider and the fake; the rest tells them apart.
func testImages(t *testing.T, names ...string) (dir string, contents map[string][]byte) {
	t.Helper()

	dir = t.TempDir()
	contents = map[string][]byte{}
	for _, name := range names {
		content := []byte("\x89PNG\r\n\x1a\n" + name)
		if strings.HasSuffix(name, ".jpg") {
			content = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, name...)
		}
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		contents[name] = content
	}

	return dir, contents
}

func hexSHA256(content []byte) string {
	sum := sha256.Sum256(content)

	return hex.EncodeToString(sum[:])
}

// imagesConfig is a googleplay_listing_images of the unit test app whose
// images are the named files of dir, each with filesha256.
func imagesConfig(dir, language, imageType string, files ...string) string {
	var images strings.Builder
	for _, file := range files {
		path := filepath.Join(dir, file)
		fmt.Fprintf(&images, "    { file = %q, sha256 = filesha256(%q) },\n", path, path)
	}

	return fmt.Sprintf(`
resource "googleplay_listing_images" "test" {
  package_name = %q
  language     = %q
  image_type   = %q
  images = [
%s  ]
}`, unitPackage, language, imageType, images.String())
}

// imagesAre checks the committed images of a language and type, by content
// in order, and that no edit was left open.
func imagesAre(fake *fakeplay.Server, language, imageType string, want ...[]byte) resource.TestCheckFunc {
	return func(*terraform.State) error {
		var got, wanted []string
		for _, image := range fake.Images(unitPackage, language, imageType) {
			got = append(got, image.Sha256)
		}
		for _, content := range want {
			wanted = append(wanted, hexSHA256(content))
		}
		if !slices.Equal(got, wanted) {
			return fmt.Errorf("the %s %s are %v, want %v", language, imageType, got, wanted)
		}

		return editsLeftOpen(fake)
	}
}

// commitsAre checks how many edits have been committed so far.
func commitsAre(fake *fakeplay.Server, want int) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if commits := len(requestsMatching(fake, `:commit`)); commits != want {
			return fmt.Errorf("%d commits, want %d: %v", commits, want, fake.Requests())
		}

		return nil
	}
}

func TestListingImagesResource_lifecycle(t *testing.T) {
	fake := newUnitFake(t)
	dir, img := testImages(t, "a.png", "b.png", "c.jpg")
	// The same content as a.png under another name.
	moved := filepath.Join(dir, "moved.png")
	if err := os.WriteFile(moved, img["a.png"], 0o600); err != nil {
		t.Fatal(err)
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             imagesAre(fake, "en-US", "phoneScreenshots"),
		Steps: []resource.TestStep{
			{
				Config: imagesConfig(dir, "en-US", "phoneScreenshots", "a.png", "b.png"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(imagesName, "id", unitPackage+"/en-US/phoneScreenshots"),
					resource.TestCheckResourceAttr(imagesName, "images.#", "2"),
					resource.TestCheckResourceAttr(imagesName, "images.0.sha256", hexSHA256(img["a.png"])),
					resource.TestCheckResourceAttr(imagesName, "store_sha256.1", hexSHA256(img["b.png"])),
					resource.TestCheckResourceAttrSet(imagesName, "ids.0"),
					resource.TestCheckResourceAttrSet(imagesName, "urls.1"),
					imagesAre(fake, "en-US", "phoneScreenshots", img["a.png"], img["b.png"]),
					commitsAre(fake, 1),
					func(*terraform.State) error {
						// One edit: everything deleted, then each file uploaded with its type.
						uploads := requestsMatching(fake, `^POST /upload/.*/listings/en-US/phoneScreenshots\?.*uploadType=multipart`)
						if len(uploads) != 2 || len(requestsMatching(fake, `^DELETE .*/listings/en-US/phoneScreenshots\?`)) != 1 {
							return fmt.Errorf("expected a deleteall and two uploads: %v", fake.Requests())
						}

						return nil
					},
				),
			},
			{
				// The same files again: nothing to do.
				Config: imagesConfig(dir, "en-US", "phoneScreenshots", "a.png", "b.png"),
				Check:  commitsAre(fake, 1),
			},
			{
				// Only a path changes, not the content: no edit is committed.
				Config: imagesConfig(dir, "en-US", "phoneScreenshots", "moved.png", "b.png"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(imagesName, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(imagesName, "images.0.file", moved),
					commitsAre(fake, 1),
				),
			},
			{
				// Reordered: replaced in one edit.
				Config: imagesConfig(dir, "en-US", "phoneScreenshots", "b.png", "a.png"),
				Check: resource.ComposeAggregateTestCheckFunc(
					imagesAre(fake, "en-US", "phoneScreenshots", img["b.png"], img["a.png"]),
					commitsAre(fake, 2),
				),
			},
			{
				// One file replaced by a JPEG.
				Config: imagesConfig(dir, "en-US", "phoneScreenshots", "b.png", "c.jpg"),
				Check: resource.ComposeAggregateTestCheckFunc(
					imagesAre(fake, "en-US", "phoneScreenshots", img["b.png"], img["c.jpg"]),
					commitsAre(fake, 3),
					func(*terraform.State) error {
						if len(requestsMatching(fake, `^POST /upload/`)) != 6 {
							return fmt.Errorf("expected six uploads in all: %v", fake.Requests())
						}

						return nil
					},
				),
			},
			{
				// Images changed in Play Console are put back.
				PreConfig: func() { fake.PutImages(unitPackage, "en-US", "phoneScreenshots", img["a.png"]) },
				Config:    imagesConfig(dir, "en-US", "phoneScreenshots", "b.png", "c.jpg"),
				Check: resource.ComposeAggregateTestCheckFunc(
					imagesAre(fake, "en-US", "phoneScreenshots", img["b.png"], img["c.jpg"]),
					commitsAre(fake, 4),
				),
			},
		},
	})
}

// An imported resource has its images from the store with no files. The
// first plan sets the files, and applying it calls Google Play for nothing.
func TestListingImagesResource_import(t *testing.T) {
	fake := newUnitFake(t)
	dir, img := testImages(t, "icon.png")
	fake.PutImages(unitPackage, "de-DE", "icon", img["icon.png"])
	config := imagesConfig(dir, "de-DE", "icon", "icon.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             imagesAre(fake, "de-DE", "icon"),
		Steps: []resource.TestStep{
			{
				Config:             config,
				ResourceName:       imagesName,
				ImportState:        true,
				ImportStateId:      unitPackage + "/de-DE/icon",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					attrs := states[0].Attributes
					if attrs["images.#"] != "1" || attrs["images.0.file"] != "" ||
						attrs["images.0.sha256"] != hexSHA256(img["icon.png"]) || attrs["image_type"] != "icon" {
						return fmt.Errorf("imported %v", attrs)
					}

					return nil
				},
			},
			{
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(imagesName, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(imagesName, "images.0.file", filepath.Join(dir, "icon.png")),
					commitsAre(fake, 0),
				),
			},
			{
				ResourceName:            imagesName,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"images.0.file"},
			},
			{
				// An import block plans setting the file, and nothing else.
				ResourceName:       imagesName,
				ImportState:        true,
				ImportStateKind:    resource.ImportBlockWithID,
				ExpectNonEmptyPlan: true,
				ImportPlanChecks: resource.ImportPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(imagesName, plancheck.ResourceActionUpdate)},
				},
			},
		},
	})
}

// Creating over the images Play already has takes them over without an edit.
func TestListingImagesResource_adoptsMatchingImages(t *testing.T) {
	fake := newUnitFake(t)
	dir, img := testImages(t, "feature.png")
	fake.PutImages(unitPackage, "en-US", "featureGraphic", img["feature.png"])
	before := fake.EditsOpened(unitPackage)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: imagesConfig(dir, "en-US", "featureGraphic", "feature.png"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(imagesName, "images.0.file", filepath.Join(dir, "feature.png")),
				resource.TestCheckResourceAttrSet(imagesName, "ids.0"),
				commitsAre(fake, 0),
				func(*terraform.State) error {
					// Only the shared read edit was opened.
					if opened := fake.EditsOpened(unitPackage) - before; opened != 1 {
						return fmt.Errorf("%d edits opened, want the one read edit", opened)
					}

					return nil
				},
			),
		}},
	})
}

// An app whose changes cannot be sent for review automatically refuses the
// plain commit; it is repeated with changesNotSentForReview and succeeds.
func TestListingImagesResource_changesNotSentForReview(t *testing.T) {
	fake := newUnitFake(t)
	fake.RequireChangesNotSentForReview(unitPackage, true)
	dir, img := testImages(t, "a.png", "b.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             imagesAre(fake, "en-US", "tenInchScreenshots"),
		Steps: []resource.TestStep{
			{
				Config: imagesConfig(dir, "en-US", "tenInchScreenshots", "a.png"),
				Check: resource.ComposeAggregateTestCheckFunc(
					imagesAre(fake, "en-US", "tenInchScreenshots", img["a.png"]),
					func(*terraform.State) error {
						if len(requestsMatching(fake, `:commit\?.*changesNotSentForReview=true`)) == 0 {
							return fmt.Errorf("no commit set changesNotSentForReview: %v", fake.Requests())
						}

						return nil
					},
				),
			},
			{
				Config: imagesConfig(dir, "en-US", "tenInchScreenshots", "a.png", "b.png"),
				Check:  imagesAre(fake, "en-US", "tenInchScreenshots", img["a.png"], img["b.png"]),
			},
		},
	})
}

// Should Play report another hash than the file's, the reported one is the
// baseline: the plan after the apply is empty, and a change in the store
// still shows.
func TestListingImagesResource_storeReportsAnotherHash(t *testing.T) {
	fake := newUnitFake(t)
	fake.ReencodeImages(true)
	dir, img := testImages(t, "a.png", "b.png")
	config := imagesConfig(dir, "en-US", "phoneScreenshots", "a.png", "b.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(imagesName, "images.0.sha256", hexSHA256(img["a.png"])),
					resource.TestCheckResourceAttr(imagesName, "store_sha256.0",
						hexSHA256(append(slices.Clone(img["a.png"]), "re-encoded"...))),
					commitsAre(fake, 1),
				),
			},
			{
				Config: config,
				Check:  commitsAre(fake, 1),
			},
			{
				// Swapped in Play Console: the order differs, and is put back.
				PreConfig: func() {
					fake.ReencodeImages(false)
					fake.PutImages(unitPackage, "en-US", "phoneScreenshots",
						append(slices.Clone(img["b.png"]), "re-encoded"...),
						append(slices.Clone(img["a.png"]), "re-encoded"...))
					fake.ReencodeImages(true)
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(imagesName, plancheck.ResourceActionUpdate)},
				},
				Check: commitsAre(fake, 2),
			},
		},
	})
}

// Destroying images that are already gone succeeds.
func TestListingImagesResource_deleteMissing(t *testing.T) {
	fake := newUnitFake(t)
	dir, _ := testImages(t, "banner.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: imagesConfig(dir, "en-US", "tvBanner", "banner.png")},
			{
				PreConfig: func() {
					fake.FailNext(http.MethodDelete, `/listings/en-US/tvBanner$`, http.StatusNotFound, "NOT_FOUND")
				},
				Config: `# no images`,
				Check: func(*terraform.State) error {
					if len(requestsMatching(fake, `^DELETE .*/listings/en-US/tvBanner`)) < 2 {
						return fmt.Errorf("the images were never deleted: %v", fake.Requests())
					}

					return editsLeftOpen(fake)
				},
			},
		},
	})
}

// A file whose content no longer has the configured hash is refused before an
// edit is opened.
func TestListingImagesResource_fileChanged(t *testing.T) {
	fake := newUnitFake(t)
	dir, _ := testImages(t, "icon.png")
	file := filepath.Join(dir, "icon.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config: fmt.Sprintf(`
resource "googleplay_listing_images" "test" {
  package_name = %q
  language     = "en-US"
  image_type   = "icon"
  images       = [{ file = %q, sha256 = %q }]
}`, unitPackage, file, strings.Repeat("0", 64)),
			ExpectError: regexp.MustCompile(`The image file has changed`),
		}},
	})

	if len(requestsMatching(fake, `^POST [^?]*/edits(\?|$)`)) != 1 || fake.OpenWriteEdits(unitPackage) != 0 {
		t.Errorf("an edit other than the read edit was opened: %v", fake.Requests())
	}
}

func TestListingImagesResource_validation(t *testing.T) {
	newUnitFake(t)
	dir, _ := testImages(t, "1.png", "2.png", "3.png", "4.png", "5.png", "6.png", "7.png", "8.png", "9.png", "not.txt")
	if err := os.WriteFile(filepath.Join(dir, "not.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	nine := []string{"1.png", "2.png", "3.png", "4.png", "5.png", "6.png", "7.png", "8.png", "9.png"}

	for name, tc := range map[string]struct {
		config string
		want   string
	}{
		"one phone screenshot":   {imagesConfig(dir, "en-US", "phoneScreenshots", "1.png"), `takes 2 to 8 images of type phoneScreenshots; 1 are configured`},
		"nine phone screenshots": {imagesConfig(dir, "en-US", "phoneScreenshots", nine...), `takes 2 to 8 images of type phoneScreenshots; 9 are configured`},
		"nine wear screenshots":  {imagesConfig(dir, "en-US", "wearScreenshots", nine...), `takes 1 to 8 images of type wearScreenshots`},
		"two icons":              {imagesConfig(dir, "en-US", "icon", "1.png", "2.png"), `exactly 1 image of type icon; 2 are configured`},
		"two feature graphics":   {imagesConfig(dir, "en-US", "featureGraphic", "1.png", "2.png"), `exactly 1 image of type featureGraphic`},
		"no images":              {imagesConfig(dir, "en-US", "promoGraphic"), `exactly 1 image of type promoGraphic; 0 are configured`},
		"no screenshots":         {imagesConfig(dir, "en-US", "tvScreenshots"), `takes 1 to 8 images of type tvScreenshots; 0 are configured`},
		"image type":             {imagesConfig(dir, "en-US", "screenshots", "1.png"), `value must be one of`},
		"language":               {imagesConfig(dir, "en_US", "icon", "1.png"), `must be a language code`},
		"upper-case hash": {strings.Replace(imagesConfig(dir, "en-US", "icon", "1.png"),
			fmt.Sprintf("filesha256(%q)", filepath.Join(dir, "1.png")), `upper("`+strings.Repeat("a", 64)+`")`, 1),
			`must be the lower-case hex SHA-256`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProviderFactories,
				Steps: []resource.TestStep{{
					Config:      tc.config,
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`(?s)` + strings.ReplaceAll(tc.want, " ", `\s+`)),
				}},
			})
		})
	}

	// A file that is not an image is refused at apply.
	t.Run("not an image", func(t *testing.T) {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProviderFactories,
			Steps: []resource.TestStep{{
				Config:      imagesConfig(dir, "en-US", "icon", "not.txt"),
				ExpectError: regexp.MustCompile(`neither a PNG nor a JPEG`),
			}},
		})
	})
}

func TestListingImagesResource_importIDMustHaveThreeParts(t *testing.T) {
	newUnitFake(t)
	dir, _ := testImages(t, "icon.png")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:        imagesConfig(dir, "en-US", "icon", "icon.png"),
			ResourceName:  imagesName,
			ImportState:   true,
			ImportStateId: unitPackage + "/en-US",
			ExpectError:   regexp.MustCompile(`package_name/language/image_type`),
		}},
	})
}

// A plan refreshing several image resources of one app, with its listings,
// reads them all in one edit.
func TestListingImagesResource_refreshOpensOneEditPerApp(t *testing.T) {
	fake := newUnitFake(t)
	dir, _ := testImages(t, "icon.png", "feature.png", "a.png", "b.png")

	var config strings.Builder
	for _, language := range []string{"en-US", "de-DE", "fr-FR"} {
		key := strings.ReplaceAll(language, "-", "_")
		fmt.Fprintf(&config, `
resource "googleplay_listing" "%[1]s" {
  package_name      = %[2]q
  language          = %[3]q
  title             = "Sample Notes"
  short_description = "Take notes"
  full_description  = "Organize notes into folders."
}
`, key, unitPackage, language)
		for _, images := range []struct {
			kind  string
			files []string
		}{
			{"icon", []string{"icon.png"}},
			{"featureGraphic", []string{"feature.png"}},
			{"phoneScreenshots", []string{"a.png", "b.png"}},
		} {
			var list []string
			for _, file := range images.files {
				path := filepath.Join(dir, file)
				list = append(list, fmt.Sprintf("{ file = %q, sha256 = filesha256(%q) }", path, path))
			}
			fmt.Fprintf(&config, `
resource "googleplay_listing_images" "%[1]s_%[2]s" {
  package_name = %[3]q
  language     = %[4]q
  image_type   = %[2]q
  images       = [%[5]s]
  depends_on   = [googleplay_listing.%[1]s]
}
`, key, images.kind, unitPackage, language, strings.Join(list, ", "))
		}
	}

	var before int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config.String(),
				// One edit per change: three listings and nine image types.
				Check: commitsAre(fake, 12),
			},
			{
				PreConfig: func() { before = fake.EditsOpened(unitPackage) },
				Config:    config.String(),
				PlanOnly:  true,
			},
			{
				PreConfig: func() {
					if opened := fake.EditsOpened(unitPackage) - before; opened != 1 {
						t.Errorf("a plan refreshing 12 resources of one app opened %d edits, want 1", opened)
					}
				},
				Config:   config.String(),
				PlanOnly: true,
			},
		},
	})
}
