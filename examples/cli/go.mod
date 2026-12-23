module github.com/zigai/strata/examples/cli

go 1.27.0

require (
	github.com/spf13/cobra v1.10.2
	github.com/zigai/strata v0.10.0
	github.com/zigai/strata/bridge/cobra v0.10.0
)

require (
	github.com/bahlo/generic-list-go v0.2.0 // indirect
	github.com/buger/jsonparser v1.1.2 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/invopop/jsonschema v0.14.0 // indirect
	github.com/pb33f/ordered-map/v2 v2.3.1 // indirect
	github.com/pelletier/go-toml/v2 v2.4.3 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
	go.yaml.in/yaml/v4 v4.0.0-rc.2 // indirect
	golang.org/x/sys v0.48.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/zigai/strata => ../..

replace github.com/zigai/strata/bridge/cobra => ../../bridge/cobra
