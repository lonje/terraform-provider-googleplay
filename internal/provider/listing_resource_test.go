// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"google.golang.org/api/androidpublisher/v3"

	"github.com/MathGaps/terraform-provider-googleplay/internal/fakeplay"
)

// listingConfig is a googleplay_listing of the unit test app. extra is added
// to the resource's body as written.
func listingConfig(language, title, short, full, extra string) string {
	return fmt.Sprintf(`
resource "googleplay_listing" "test" {
  package_name      = %q
  language          = %q
  title             = %q
  short_description = %q
  full_description  = %q
  %s
}`, unitPackage, language, title, short, full, extra)
}

// listingIs checks the committed listing of a language and that no edit was
// left open.
func listingIs(fake *fakeplay.Server, language string, want *androidpublisher.Listing) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := fake.Listing(unitPackage, language)
		if want == nil {
			if got != nil {
				return fmt.Errorf("the %s listing still exists: %+v", language, got)
			}
		} else {
			if got == nil {
				return fmt.Errorf("the %s listing was not committed", language)
			}
			if got.Title != want.Title || got.ShortDescription != want.ShortDescription ||
				got.FullDescription != want.FullDescription || got.Video != want.Video {
				return fmt.Errorf("the %s listing is %+v, want %+v", language, got, want)
			}
		}
		if err := editsLeftOpen(fake); err != nil {
			return err
		}

		return nil
	}
}

func TestListingResource_lifecycle(t *testing.T) {
	fake := newUnitFake(t)

	const name = "googleplay_listing.test"
	const video = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	// 30, 80 and 4000 characters, each of two bytes: the limits count
	// characters, not bytes.
	title := strings.Repeat("Ж", listingTitleMax)
	short := strings.Repeat("ш", listingShortDescriptionMax)
	full := strings.Repeat("щ", listingFullDescriptionMax)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             listingIs(fake, "ru-RU", nil),
		Steps: []resource.TestStep{
			{
				Config: listingConfig("ru-RU", "Прыгун", "Короткое описание", "Полное описание",
					fmt.Sprintf("video = %q", video)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", unitPackage+"/ru-RU"),
					resource.TestCheckResourceAttr(name, "video", video),
					listingIs(fake, "ru-RU", &androidpublisher.Listing{
						Title: "Прыгун", ShortDescription: "Короткое описание", FullDescription: "Полное описание", Video: video,
					}),
				),
			},
			importSteps(name)[0],
			importSteps(name)[1],
			{
				// Texts at their limits, and no video: the one set is removed.
				Config: listingConfig("ru-RU", title, short, full, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", unitPackage+"/ru-RU"),
					resource.TestCheckResourceAttr(name, "video", ""),
					listingIs(fake, "ru-RU", &androidpublisher.Listing{
						Title: title, ShortDescription: short, FullDescription: full,
					}),
				),
			},
			importSteps(name)[0],
			importSteps(name)[1],
			{
				// A listing deleted in Play Console is planned for creation.
				PreConfig: func() { fake.DeleteListing(unitPackage, "ru-RU") },
				Config:    listingConfig("ru-RU", title, short, full, ""),
				Check: listingIs(fake, "ru-RU", &androidpublisher.Listing{
					Title: title, ShortDescription: short, FullDescription: full,
				}),
			},
			{
				// A new language replaces the resource: the old listing is
				// deleted and the new one written.
				Config: listingConfig("uk", "Стрибун", "Короткий опис", "Повний опис", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", unitPackage+"/uk"),
					listingIs(fake, "ru-RU", nil),
					listingIs(fake, "uk", &androidpublisher.Listing{
						Title: "Стрибун", ShortDescription: "Короткий опис", FullDescription: "Повний опис",
					}),
				),
			},
		},
	})

	if commits := requestsMatching(fake, `:commit\?.*changesNotSentForReview`); len(commits) != 0 {
		t.Errorf("an app that sends changes for review was committed with changesNotSentForReview: %v", commits)
	}
}

// Creating the listing of a language that has one takes it over: no import is
// needed, and the configured texts replace what Play Console holds.
func TestListingResource_adoptsAnExistingListing(t *testing.T) {
	fake := newUnitFake(t)
	fake.PutListing(unitPackage, &androidpublisher.Listing{
		Language:         "en-US",
		Title:            "Old title",
		ShortDescription: "Old short",
		FullDescription:  "Old full",
		Video:            "https://www.youtube.com/watch?v=old",
	})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             listingIs(fake, "en-US", nil),
		Steps: []resource.TestStep{
			{
				Config: listingConfig("en-US", "Sample Notes", "Take notes", "Organize notes into folders.", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("googleplay_listing.test", "id", unitPackage+"/en-US"),
					listingIs(fake, "en-US", &androidpublisher.Listing{
						Title: "Sample Notes", ShortDescription: "Take notes", FullDescription: "Organize notes into folders.",
					}),
				),
			},
		},
	})
}

// An app whose changes cannot be sent for review automatically refuses the
// plain commit; it is repeated with changesNotSentForReview and succeeds.
func TestListingResource_changesNotSentForReview(t *testing.T) {
	fake := newUnitFake(t)
	fake.RequireChangesNotSentForReview(unitPackage, true)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		CheckDestroy:             listingIs(fake, "en-US", nil),
		Steps: []resource.TestStep{
			{
				Config: listingConfig("en-US", "Sample Notes", "Take notes", "Organize notes into folders.", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					listingIs(fake, "en-US", &androidpublisher.Listing{
						Title: "Sample Notes", ShortDescription: "Take notes", FullDescription: "Organize notes into folders.",
					}),
					func(*terraform.State) error {
						if len(requestsMatching(fake, `:commit\?.*changesNotSentForReview=true`)) == 0 {
							return fmt.Errorf("no commit set changesNotSentForReview: %v", fake.Requests())
						}

						return nil
					},
				),
			},
			{
				Config: listingConfig("en-US", "Sample Notes Plus", "Take notes", "Organize notes into folders.", ""),
				Check: listingIs(fake, "en-US", &androidpublisher.Listing{
					Title: "Sample Notes Plus", ShortDescription: "Take notes", FullDescription: "Organize notes into folders.",
				}),
			},
		},
	})
}

// Destroying a listing that is already gone succeeds.
func TestListingResource_deleteMissing(t *testing.T) {
	fake := newUnitFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: listingConfig("en-US", "Sample Notes", "Take notes", "Organize notes into folders.", ""),
			},
			{
				// The listing vanishes between the refresh and the delete.
				PreConfig: func() {
					fake.FailNext(http.MethodDelete, `/listings/en-US$`, http.StatusNotFound, "NOT_FOUND")
				},
				Config: `# no listing`,
				Check: func(*terraform.State) error {
					if len(requestsMatching(fake, `^DELETE .*/listings/en-US`)) == 0 {
						return fmt.Errorf("the listing was never deleted: %v", fake.Requests())
					}
					if err := editsLeftOpen(fake); err != nil {
						return err
					}

					return nil
				},
			},
		},
	})
}

func TestListingResource_validation(t *testing.T) {
	newUnitFake(t)

	long := func(n int) string { return strings.Repeat("ж", n) }
	for name, tc := range map[string]struct {
		config string
		want   string
	}{
		"title":             {listingConfig("en-US", long(listingTitleMax+1), "s", "f", ""), `title.*character count must be between 1 and 30`},
		"short description": {listingConfig("en-US", "t", long(listingShortDescriptionMax+1), "f", ""), `short_description.*character count must be between 1 and 80`},
		"full description":  {listingConfig("en-US", "t", "s", long(listingFullDescriptionMax+1), ""), `full_description.*character count must be between 1 and 4000`},
		"empty title":       {listingConfig("en-US", "", "s", "f", ""), `character count must be between 1 and 30`},
		"language":          {listingConfig("en_US", "t", "s", "f", ""), `must be a language code`},
		"language slash":    {listingConfig("en/US", "t", "s", "f", ""), `must be a language code`},
		"video":             {listingConfig("en-US", "t", "s", "f", `video = "youtube"`), `must be a web address`},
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
}

func TestListingResource_importIDMustHaveTwoParts(t *testing.T) {
	newUnitFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{{
			Config:        listingConfig("en-US", "Sample Notes", "Take notes", "Organize notes into folders.", ""),
			ResourceName:  "googleplay_listing.test",
			ImportState:   true,
			ImportStateId: unitPackage,
			ExpectError:   regexp.MustCompile(`package_name/language`),
		}},
	})
}

// Google Play limits the edits an account may open in a day. A plan refreshes
// every listing of an app, and they all read in one edit: refreshing many
// listings costs one edit, not one each.
func TestListingResource_refreshOpensOneEditPerApp(t *testing.T) {
	fake := newUnitFake(t)

	languages := []string{"de-DE", "en-US", "es-ES", "fr-FR", "it-IT", "ja-JP", "pt-BR", "ru-RU"}
	var config strings.Builder
	for i, language := range languages {
		fmt.Fprintf(&config, `
resource "googleplay_listing" "l%d" {
  package_name      = %q
  language          = %q
  title             = "Sample Notes"
  short_description = "Take notes"
  full_description  = "Organize notes into folders."
}
`, i, unitPackage, language)
	}

	var before int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config.String(),
				Check: func(*terraform.State) error {
					// One edit per change.
					if commits := len(requestsMatching(fake, `:commit`)); commits != len(languages) {
						return fmt.Errorf("%d commits, want one per listing", commits)
					}

					return editsLeftOpen(fake)
				},
			},
			{
				PreConfig: func() { before = fake.EditsOpened(unitPackage) },
				Config:    config.String(),
				PlanOnly:  true,
			},
			{
				PreConfig: func() {
					if opened := fake.EditsOpened(unitPackage) - before; opened != 1 {
						t.Errorf("a plan refreshing %d listings opened %d edits, want 1", len(languages), opened)
					}
				},
				Config:   config.String(),
				PlanOnly: true,
			},
		},
	})
}
