# The version comes from the last aggkit/vX.Y.Z tag, without the component prefix: aggkit/v0.9.0 gives v0.9.0.
# Without such a tag (a clone without tags, or a commit older than the first component tag) it is the short commit.
VERSION := $(shell git describe --tags --always --match 'aggkit/v*' | sed 's|^aggkit/||')
GITREV := $(shell git rev-parse --short HEAD)
GITBRANCH := $(shell git rev-parse --abbrev-ref HEAD)
DATE := $(shell LANG=US date +"%a, %d %b %Y %X %z")
