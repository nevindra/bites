package config

import "github.com/nevindra/bites"

// Secret is bites.Secret, for a program that imports only this package: a setting that is a
// password, a token or a URL with credentials, which prints as [secret] under every verb, in a log
// and in JSON, and is read with Reveal. It is filled from text like any other setting, and has no
// flag, because the command line is visible to every user of the machine.
type Secret = bites.Secret
