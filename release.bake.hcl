# Build every release output in one graph so shared verification runs once.
variable "RELEASE_TAG" {
  default = "development"
}
variable "SOURCE_COMMIT" {
  default = ""
}

group "release" {
  targets = ["binaries", "plugins", "image"]
}

target "release-base" {
  context = "."
  dockerfile = "Dockerfile"
  args = { PIPED_VERSION = RELEASE_TAG }
}

target "binaries" {
  inherits = ["release-base"]
  target = "binary"
  platforms = ["linux/amd64", "linux/arm64"]
  no-cache-filter = ["checked"]
  output = ["type=local,dest=dist/binaries"]
}

target "plugins" {
  inherits = ["release-base"]
  target = "plugins"
  platforms = ["linux/amd64"]
  output = ["type=local,dest=dist"]
}

target "image" {
  inherits = ["release-base"]
  target = "runtime"
  platforms = ["linux/amd64", "linux/arm64"]
  no-cache-filter = ["checked"]
  labels = {
    "org.opencontainers.image.source" = "https://github.com/dj0rdj3/piped"
    "org.opencontainers.image.revision" = SOURCE_COMMIT
    "org.opencontainers.image.version" = RELEASE_TAG
  }
  output = ["type=image,name=ghcr.io/dj0rdj3/piped,push-by-digest=true,name-canonical=true,push=true"]
}
