module github.com/diadata-org/diadata/blockchain/diaStarlayOracleService

go 1.14

require (
	github.com/diadata-org/diadata v1.4.1-rc-30
	github.com/ethereum/go-ethereum v1.10.10
	github.com/machinebox/graphql v0.2.2
	github.com/matryer/is v1.4.1 // indirect
	github.com/tidwall/gjson v1.12.1
)

// Upstream repository was deleted; only its go.mod is needed for module graph resolution.
replace github.com/carterjones/go-cloudflare-scraper => ./stubs/go-cloudflare-scraper
