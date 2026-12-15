<!--
The release workflow publishes the section for the tagged version as the
release notes, and refuses to release a version whose heading still says
"(Unreleased)". Before tagging vX.Y.Z, change the heading to a dated one:

    ## X.Y.Z (October 9, 2026)
-->

## 0.3.0 (Unreleased)

FEATURES:

* **`googleplay_listing`.** The store listing of an app in one language: its
  title, short description, full description and promotional video, written
  with `edits.listings.update` in a committed edit. The lengths are checked in
  characters, not bytes, against Google Play's limits of 30, 80 and 4000.
  Creating the listing of a language that already has one takes it over, with
  no import needed first; destroying the resource deletes the listing. Import
  id: `package_name/language`.
* **`googleplay_listing_images`.** The graphics or screenshots of one image
  type of a listing language (`phoneScreenshots`, `sevenInchScreenshots`,
  `tenInchScreenshots`, `tvScreenshots`, `wearScreenshots`, `icon`,
  `featureGraphic`, `promoGraphic` or `tvBanner`), in order, each a local PNG
  or JPEG file with its `filesha256`. The hashes are compared, in order, with
  the `sha256` Google Play reports for each image (`edits.images.list`, read
  in the app's shared read edit); when they match nothing is uploaded, and
  otherwise every image of the type is deleted (`deleteall`) and the files are
  uploaded in order, all in one committed edit. The counts Play documents are
  checked at plan time: 2 to 8 phone screenshots, up to 8 of each other kind,
  exactly one of each graphic. Destroying the resource deletes the images.
  Import id: `package_name/language/image_type`.

ENHANCEMENTS:

* **Apps whose changes cannot be sent for review automatically.** When Google
  Play refuses an edit's commit and asks for `changesNotSentForReview`, as it
  does for an app with managed publishing, the commit is repeated once with it
  set. The changes are saved and are sent for review from Play Console. This
  applies to every resource that commits an edit (`googleplay_track`,
  `googleplay_track_testers`, `googleplay_listing` and
  `googleplay_listing_images`).
* **Reads share one edit per app.** Google Play limits how many edits a
  developer account may open in a day, and every refresh of a track, a tester
  list or a listing used to open one: a plan of four apps with a listing in 34
  languages each opened about 140 edits, and a few plans and an apply used up
  the day's quota (`Daily edit creation quota exceeded`). Now the first read of
  an app opens an edit and every later read of the app in the same plan or
  apply reuses it, so a plan costs one edit per app. The read edit is never
  committed and is left for Google Play to expire. When Play no longer knows it
  (expired, deleted, or invalidated by a commit made elsewhere) a new one is
  opened and the read repeated; a change committed by the provider makes the
  next read open a new one, so it sees the change. Each change still opens and
  commits an edit of its own.

## 0.2.0 (October 12, 2026)

FEATURES:

* **`googleplay_subscription_offer`.** A subscription offer on one
  auto-renewing base plan: one or two phases (a free trial, a single payment
  or discounted recurring payments), each priced per region as a price, an
  absolute discount, a relative discount or free, and for regions Google Play
  launches in later; acquisition or upgrade targeting, or none for a
  developer-determined offer; offer tags; and a state reached through the
  activate and deactivate calls. Changes are patched in place with an update
  mask naming only what changed. A draft offer is deleted on destroy; one that
  has been activated cannot be, and is deactivated and removed from state with
  a warning. Import id: `package_name/product_id/base_plan_id/offer_id`.

* **`googleplay_subscriptions` data source.** Every subscription of an app,
  ordered by product id, with its titles, its base plans (id, state, kind and
  billing period) and the id and state of each base plan's offers, for finding
  the ids a configuration refers to and writing import blocks. A read follows
  every page of `subscriptions.list`, then lists every offer of the app in one
  paged `offers.list` across all subscriptions; it never reads an offer one by
  one.

BUG FIXES:

* **A product or offer whose read after create fails stays in state, untainted.** A failure after
  the create succeeded -- reading it back, or moving a base plan, purchase option or offer to the
  state configured -- was an error, and Terraform taints an object whose create returns one and
  plans its replacement. Replacing it means creating its id again, which Google Play refuses
  forever. These are now warnings: `googleplay_subscription`, `googleplay_one_time_product` and
  `googleplay_subscription_offer` keep what was created in state as configured (Terraform refuses a
  create whose result differs from the plan), the next refresh reads what Google Play holds, and
  the next apply finishes the job as an ordinary update.

## 0.1.1 (October 8, 2026)

BUG FIXES:

* **A user who holds only per-app grants can now be created.** Google Play
  refuses to create a user with no permission at all (`Error 400: No
  permissions set for this user.`), and the provider created the user first
  and its grant second, so a `googleplay_user` without
  `developer_account_permissions` plus a `googleplay_app_grant` could be
  imported and never created. Creating such a `googleplay_user` now calls
  nothing: it records the user in state, with a warning, and the first
  `googleplay_app_grant` that refers to it invites the user and grants the
  permission in a single `users.create` call. Further grants of the same user
  are added as before, and the grants of one user are applied one at a time,
  so the order they run in does not matter. A user declared this way with no
  grant does not exist in Play Console, and each plan proposes to create it.
  A user with account-wide permissions is created as before.
* **`CAN_ACCESS_APP` is rejected in `googleplay_app_grant`.** Google Play
  accepts it and stores `CAN_VIEW_APP_QUALITY` and `CAN_VIEW_NON_FINANCIAL_DATA`
  in its place, so a grant created with it ended in `Provider produced
  inconsistent result after apply` and a tainted resource. It is now refused at
  validation, with the two permissions to write instead. The deprecated
  account-wide `CAN_SEE_ALL_APPS` and `CAN_CHANGE_MANAGED_PLAY_SETTING_GLOBAL`
  produce a warning.
* **A permission Google Play replaces is reported by name.** When a user or a
  grant is stored with other permissions than were asked for, the apply fails
  with an error that lists what was asked for, what was stored and the
  difference, in place of the framework's bare inconsistent-result error. A
  user or grant that was being created is removed again, so nothing is left
  behind or tainted; an update is kept, and state records what was stored.

## 0.1.0 (October 8, 2026)

The first release.

FEATURES:

* **`googleplay_user` and `googleplay_app_grant`.** The users of a Play Console
  developer account, their account-wide permissions and their per-app
  permissions. Import ids: `email` and `email/package_name`.
* **`googleplay_track` and `googleplay_track_testers`.** Custom closed testing
  tracks, and the Google Groups that can test a track. Changes go through the
  API's edits, serialized per app. Import id: `package_name/track`.
* **`googleplay_subscription`.** A subscription with its listings, tax and
  compliance settings, and its base plans: auto-renewing, prepaid or
  installments, with regional prices and a state reached through the
  activate and deactivate calls. Import id: `package_name/product_id`.
* **`googleplay_one_time_product`.** A one-time product on the
  `monetization.onetimeproducts` API, with its listings, tax settings and
  purchase options. Import id: `package_name/product_id`.
* **`googleplay_tracks` and `googleplay_converted_region_prices` data sources.**
  The tracks of an app, and one price converted into every region's.
* **`googleplay_users` data source.** Every user of the developer account with
  their account-wide permissions and per-app grants, for writing import blocks
  from what already exists.

NOTES:

* Prices are decimal strings converted to the API's units and nanos exactly;
  `"4.50"` and `"4.5"` are the same amount.
* The API cannot delete a track, a base plan that has been activated, or a
  subscription that has had one. See the README for how each resource behaves.
* Subscription offers and price migration for existing subscribers are not
  managed yet.
