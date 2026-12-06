module github.com/nevindra/bites/modules/sqlitesession

go 1.27

require (
	github.com/nevindra/bites v0.0.0-20261206115600-e814b58c0e97
	github.com/nevindra/bites/modules/sqlite v0.0.0-20261206115600-e814b58c0e97
)

require (
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.49.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.63.0 // indirect
)

// modules/sqlite is not pushed yet, so no commit holds it and the pin above names a commit without
// it: the replace lets the workspace and GOWORK=off read it from the tree until cmd/release pins it.
replace github.com/nevindra/bites/modules/sqlite => ../sqlite
