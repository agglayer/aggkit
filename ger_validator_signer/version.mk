# The version comes from the last ger_validator_signer/vX.Y.Z tag, without the component prefix:
# ger_validator_signer/v0.2.0 gives v0.2.0. Without such a tag (a clone without tags, or a commit older than the
# first component tag) it is the short commit.
VERSION := $(shell git describe --tags --always --match 'ger_validator_signer/v*' | sed 's|^ger_validator_signer/||')
GITREV := $(shell git rev-parse --short HEAD)
GITBRANCH := $(shell git rev-parse --abbrev-ref HEAD)
DATE := $(shell LANG=US date +"%a, %d %b %Y %X %z")
