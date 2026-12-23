module github.com/nevindra/bites/examples/shop

go 1.27

require (
	github.com/nevindra/bites v0.2.1-0.20261223133908-aa675bdb5f5b
	github.com/nevindra/bites/modules/config v0.2.0
)

require go.yaml.in/yaml/v3 v3.0.6 // indirect

// While the example lives beside the core, it builds against the core and the modules beside it
// (ADR 0070).
replace (
	github.com/nevindra/bites => ../..
	github.com/nevindra/bites/modules/config => ../../modules/config
)
