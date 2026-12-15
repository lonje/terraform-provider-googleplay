# The phone screenshots of the English (United States) listing, in the order
# of their file names (1.png, 2.png, ...). filesha256 makes a changed file
# change the plan; the files are read only when they are uploaded.
locals {
  phone_screenshots = sort(fileset(path.module, "store/en-US/phoneScreenshots/*.png"))
}

resource "googleplay_listing_images" "en_us_phone" {
  package_name = "com.example.app"
  language     = "en-US"
  image_type   = "phoneScreenshots"
  images = [for file in local.phone_screenshots : {
    file   = "${path.module}/${file}"
    sha256 = filesha256("${path.module}/${file}")
  }]
}

# The graphics, each named after its image type: store/en-US/icon.png,
# store/en-US/featureGraphic.png. Each type takes exactly one image.
resource "googleplay_listing_images" "en_us_graphics" {
  for_each = fileset(path.module, "store/en-US/{icon,featureGraphic,promoGraphic,tvBanner}.png")

  package_name = "com.example.app"
  language     = "en-US"
  image_type   = trimsuffix(basename(each.value), ".png")
  images = [{
    file   = "${path.module}/${each.value}"
    sha256 = filesha256("${path.module}/${each.value}")
  }]
}
