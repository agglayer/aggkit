# The version is the last tag of the component, ger_validator_signer/vX.Y.Z, without its prefix: ger_validator_signer/v0.13.0 gives v0.13.0.
# Releases that are tagged without a prefix (vX.Y.Z) count too, and the tags of the other components never do.
# Without a matching tag it is the short commit.
VERSION := $(shell git describe --tags --always --match 'ger_validator_signer/v*' --match 'v[0-9]*' | sed 's|^ger_validator_signer/||')
GITREV := $(shell git rev-parse --short HEAD)
GITBRANCH := $(shell git rev-parse --abbrev-ref HEAD)
DATE := $(shell LANG=US date +"%a, %d %b %Y %X %z")
