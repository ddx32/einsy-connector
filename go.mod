// A driver module for the Original Prusa MK2.5, MK2.5S, MK3 and MK3S. It
// speaks to the printer's Einsy board over its serial line, and the server
// reaches it over the plugin wire (ADR-20261123-sat).
//
// It builds against the sdk alone, outside the core's Go module. Until the sdk
// is tagged with driverwire, the replace below binds it to the core submodule
// in .core/, where the marketplace builder checks the core out too.
module github.com/ddx32/einsy-connector

go 1.26.11

require (
	github.com/prusa3d/prusa-connect/sdk v0.0.0-00010101000000-000000000000
	golang.org/x/sys v0.50.0
)

require gopkg.in/yaml.v3 v3.0.1

replace github.com/prusa3d/prusa-connect/sdk => ./.core/sdk
