package main

import (
	"context"
	"fmt"
	"io/ioutil"
	"log"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	diaOracleServiceV2 "github.com/diadata-org/diadata/pkg/dia/scraper/blockchain-scrapers/blockchains/ethereum/diaOracleServiceV2"
	models "github.com/diadata-org/diadata/pkg/model"
	"github.com/diadata-org/diadata/pkg/utils"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/tidwall/gjson"
)

var diaBaseUrl string
var fairPriceStalenessTimeout time.Duration

// diaOracleV3MetaAbi exposes DIAOracleV3Meta's read-only getValueByConfig function,
// which lets a caller override the window size for a single read without touching
// contract state.
var diaOracleV3MetaAbi = `[{"inputs":[{"internalType":"string","name":"key","type":"string"},{"internalType":"uint256","name":"customWindowSize","type":"uint256"},{"internalType":"address","name":"customMethodology","type":"address"},{"internalType":"uint256","name":"customTimeoutSeconds","type":"uint256"},{"internalType":"uint256","name":"customThreshold","type":"uint256"}],"name":"getValueByConfig","outputs":[{"internalType":"uint128","name":"","type":"uint128"},{"internalType":"uint128","name":"","type":"uint128"}],"stateMutability":"view","type":"function"},{"inputs":[],"name":"priceMethodology","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},{"inputs":[],"name":"getTimeoutSeconds","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},{"inputs":[],"name":"getThreshold","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"}]`

// oracleIntentRegistryAbi exposes OracleIntentRegistry's read-only
// getLatestIntentByType function, used as an alternative price source when
// USE_LUMINA_SOURCE is set. Each returned OracleIntent carries a signed,
// relayed price point rather than a direct oracle aggregation.
var oracleIntentRegistryAbi = `[{"inputs":[{"internalType":"string","name":"intentType","type":"string"},{"internalType":"string","name":"symbol","type":"string"}],"name":"getLatestIntentByType","outputs":[{"components":[{"internalType":"string","name":"intentType","type":"string"},{"internalType":"string","name":"version","type":"string"},{"internalType":"uint256","name":"chainId","type":"uint256"},{"internalType":"uint256","name":"nonce","type":"uint256"},{"internalType":"uint256","name":"expiry","type":"uint256"},{"internalType":"string","name":"symbol","type":"string"},{"internalType":"uint256","name":"price","type":"uint256"},{"internalType":"uint256","name":"timestamp","type":"uint256"},{"internalType":"string","name":"source","type":"string"},{"internalType":"bytes","name":"signature","type":"bytes"},{"internalType":"address","name":"signer","type":"address"}],"internalType":"struct OracleIntentUtils.OracleIntent","name":"intent","type":"tuple"}],"stateMutability":"view","type":"function"}]`

// oracleIntentType is the only intent type DIA's feeders currently register.
const oracleIntentType = "OracleUpdate"

// guardedValWindowSize approximates the old 4-minute GQL lookback window: most
// oracles here write every 30s, so 8 history entries span ~4 minutes.
const guardedValWindowSize = 8

// METAVALUE_DECIMALS is DIAOracleV3Meta's and OracleIntentRegistry's shared
// fixed-point scale: both return values scaled by 1e18.
const METAVALUE_DECIMALS = 1e18

var diaOracleV3MetaContract *bind.BoundContract
var oracleIntentRegistryContract *bind.BoundContract
var metaMethodology common.Address
var metaTimeoutSeconds *big.Int
var metaThreshold *big.Int

// oracleIntent mirrors OracleIntentUtils.OracleIntent's field order exactly;
// abi.JSON unpacks the tuple into this struct via its ABI "tuple" return.
type oracleIntent struct {
	IntentType string
	Version    string
	ChainId    *big.Int
	Nonce      *big.Int
	Expiry     *big.Int
	Symbol     string
	Price      *big.Int
	Timestamp  *big.Int
	Source     string
	Signature  []byte
	Signer     common.Address
}

func main() {
	key := utils.Getenv("PRIVATE_KEY", "")
	key_password := utils.Getenv("PRIVATE_KEY_PASSWORD", "")
	deployedContract := utils.Getenv("DEPLOYED_CONTRACT", "")
	blockchainNode := utils.Getenv("BLOCKCHAIN_NODE", "")
	coingeckoApiKey := utils.Getenv("COINGECKO_API_KEY", "")
	diaBaseUrl = utils.Getenv("DIA_BASE_URL", "https://api.diadata.org")
	fairPriceStalenessSeconds, err := strconv.Atoi(utils.Getenv("FAIR_PRICE_STALENESS_SECONDS", "3600"))
	if err != nil {
		log.Fatalf("Failed to parse fairPriceStalenessSeconds: %v", err)
	}
	fairPriceStalenessTimeout = time.Duration(fairPriceStalenessSeconds) * time.Second
	sleepSeconds, err := strconv.Atoi(utils.Getenv("SLEEP_SECONDS", "10"))
	if err != nil {
		log.Fatalf("Failed to parse sleepSeconds: %v")
	}
	frequencySeconds, err := strconv.Atoi(utils.Getenv("FREQUENCY_SECONDS", "120"))
	if err != nil {
		log.Fatalf("Failed to parse frequencySeconds: %v")
	}
	chainId, err := strconv.ParseInt(utils.Getenv("CHAIN_ID", "1"), 10, 64)
	if err != nil {
		log.Fatalf("Failed to parse chainId: %v")
	}
	deviationPermille, err := strconv.Atoi(utils.Getenv("DEVIATION_PERMILLE", "10"))
	if err != nil {
		log.Fatalf("Failed to parse deviationPermille: %v")
	}
	metaAddr := utils.Getenv("DIA_ORACLE_V3_META_ADDR", "0xBd82Fc0067CA5977b86c6EDB579f90DFcFb62D7d")
	metaRpc := utils.Getenv("DIA_ORACLE_V3_META_RPC", "https://rpc.diadata.org")
	useLuminaSource, err := strconv.ParseBool(utils.Getenv("USE_LUMINA_SOURCE", "false"))
	if err != nil {
		log.Fatalf("Failed to parse useLuminaSource: %v", err)
	}
	intentRegistryAddr := utils.Getenv("ORACLE_INTENT_REGISTRY_ADDR", "0x5612599CF48032d7428399d5Fcb99eDcc75c06A7")
	intentRegistryRpc := utils.Getenv("ORACLE_INTENT_REGISTRY_RPC", "https://rpc.diadata.org")

	addresses := []string{
		"0xdAC17F958D2ee523a2206206994597C13D831ec7", //USDT
		"0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48", //USDC
		"0x0000000000000000000000000000000000000000", //ETH
		"0x2260FAC5E5542a773Aa44fBCfeDf7C193bc2C599", //WBTC
		"0x0000000000000000000000000000000000000000", //ASTR
		"0x6B175474E89094C44Da98b954EedeAC495271d0F", //DAI
		"0x0000000000000000000000000000000000000000", //BNB
		"0x0000000000000000000000000000000000000000", //DOT
		"vDOT",                                       //vDOT
		"vASTR",                                      //vASTR
	}
	blockchains := []string{
		"Ethereum",          //USDT
		"Ethereum",          //USDC
		"Ethereum",          //ETH
		"Ethereum",          //WBTC
		"Astar",             //ASTR
		"Ethereum",          //DAI
		"BinanceSmartChain", //BNB
		"Polkadot",          //DOT
		"Bifrost",           //vDOT
		"Bifrost",           //vASTR
	}
	cgNames := []string{
		"tether",
		"usd-coin",
		"ethereum",
		"wrapped-bitcoin",
		"astar",
		"dai",
		"binancecoin",
		"polkadot",
		"voucher-dot",
		"bifrost-voucher-astr",
	}
	symbols := []string{
		"USDT",
		"USDC",
		"ETH",
		"WBTC",
		"ASTR",
		"DAI",
		"BNB",
		"DOT",
		"vDOT",
		"vASTR",
	}
	oldPrices := make(map[int]float64)

	/*
	 * Setup connection to contract, deploy if necessary
	 */

	conn, err := ethclient.Dial(blockchainNode)
	if err != nil {
		log.Fatalf("Failed to connect to the Ethereum client: %v", err)
	}

	auth, err := bind.NewTransactorWithChainID(strings.NewReader(key), key_password, big.NewInt(chainId))
	if err != nil {
		log.Fatalf("Failed to create authorized transactor: %v", err)
	}

	var contract *diaOracleServiceV2.DIAOracleV2
	err = deployOrBindContract(deployedContract, conn, auth, &contract)
	if err != nil {
		log.Fatalf("Failed to Deploy or Bind contract: %v", err)
	}

	if useLuminaSource {
		intentConn, err := ethclient.Dial(intentRegistryRpc)
		if err != nil {
			log.Fatalf("Failed to connect to the OracleIntentRegistry Ethereum client: %v", err)
		}
		parsedIntentRegistryAbi, err := abi.JSON(strings.NewReader(oracleIntentRegistryAbi))
		if err != nil {
			log.Fatalf("Failed to parse oracleIntentRegistryAbi: %v", err)
		}
		oracleIntentRegistryContract = bind.NewBoundContract(common.HexToAddress(intentRegistryAddr), parsedIntentRegistryAbi, intentConn, nil, nil)
	} else {
		metaConn, err := ethclient.Dial(metaRpc)
		if err != nil {
			log.Fatalf("Failed to connect to the DIAOracleV3Meta Ethereum client: %v", err)
		}
		parsedMetaAbi, err := abi.JSON(strings.NewReader(diaOracleV3MetaAbi))
		if err != nil {
			log.Fatalf("Failed to parse diaOracleV3MetaAbi: %v", err)
		}
		diaOracleV3MetaContract = bind.NewBoundContract(common.HexToAddress(metaAddr), parsedMetaAbi, metaConn, nil, nil)

		// Fetch the Meta contract's currently configured methodology/timeout/threshold
		// so getValueByConfig can be called with everything unchanged except windowSize.
		err = loadMetaConfig()
		if err != nil {
			log.Fatalf("Failed to load DIAOracleV3Meta config: %v", err)
		}
	}

	ticker := time.NewTicker(time.Duration(frequencySeconds) * time.Second)
	/*
	 * Update Oracle periodically with top coins
	 */
	go func() {
		for range ticker.C {
			for i, address := range addresses {
				blockchain := blockchains[i]
				oldPrice := oldPrices[i]
				coingeckoName := cgNames[i]
				symbol := symbols[i]
				log.Println("old price", oldPrice)
				oldPrice, err = periodicOracleUpdateHelper(oldPrice, deviationPermille, auth, contract, conn, blockchain, address, symbol, chainId, coingeckoName, coingeckoApiKey, useLuminaSource)
				oldPrices[i] = oldPrice
				if err != nil {
					log.Println(err)
				}
				time.Sleep(time.Duration(sleepSeconds) * time.Second)
			}
		}
	}()
	select {}
}

func periodicOracleUpdateHelper(oldPrice float64, deviationPermille int, auth *bind.TransactOpts, contract *diaOracleServiceV2.DIAOracleV2, conn *ethclient.Client, blockchain string, address string, symbol string, chainId int64, coingeckoName, coingeckoApiKey string, useLuminaSource bool) (float64, error) {

	// Empty quotation for our request
	var rawQ *models.Quotation
	rawQ = new(models.Quotation)
	var err error
	// special case: vDOT and vASTR
	if (address == "vASTR" || address == "vDOT") && blockchain == "Bifrost" {
		if useLuminaSource {
			// OracleIntentRegistry registers vDOT/vASTR under their bare symbol,
			// unlike every other asset which uses the "<SYMBOL>/USD" convention.
			intentPrice, err := getIntentValueByKey(address)
			if err != nil {
				log.Fatalf("Failed to retrieve %s intent value: %v", address, err)
				return oldPrice, err
			}
			rawQ.Price = intentPrice
		} else {
			fairPrice, err := getFairPriceFromDia(address)
			if err != nil {
				// Skip only this update; the caller logs the error and moves on to the next asset.
				return oldPrice, fmt.Errorf("skipping %s update, failed to retrieve fair price data from DIA: %w", address, err)
			}
			rawQ.Price = fairPrice
		}
		rawQ.Symbol = address
	} else if useLuminaSource {
		// Get price from OracleIntentRegistry and update Oracle
		intentPrice, err := getIntentValue(symbol)
		if err != nil {
			log.Fatalf("Failed to retrieve %s intent value: %v", symbol, err)
			return oldPrice, err
		}
		rawQ.Price = intentPrice
		rawQ.Symbol = symbol
	} else {
		// Get price from DIAOracleV3Meta and update Oracle
		metaPrice, err := getMetaValue(symbol)
		if err != nil {
			log.Fatalf("Failed to retrieve %s meta value: %v", symbol, err)
			return oldPrice, err
		}
		rawQ.Price = metaPrice
		rawQ.Symbol = symbol
	}
	rawQ.Name = rawQ.Symbol

	// Check for deviation
	newPrice := rawQ.Price

	if (newPrice > (oldPrice * (1 + float64(deviationPermille)/1000))) || (newPrice < (oldPrice * (1 - float64(deviationPermille)/1000))) {
		log.Println("Entering deviation based update zone")
		rawQ.Price = newPrice

		// Prices sourced from OracleIntentRegistry are already guarded by the
		// attestor (it cross-checks against external prices before signing), so
		// skip the redundant CoinGecko guardian check here for non-vDOT/vASTR
		// assets. vDOT and vASTR keep their CoinGecko guardian regardless of
		// useLuminaSource, since OracleIntentRegistry has no equivalent of the
		// attestor's cross-check for those two.
		// For vDOT and vASTR do the "deviation from previous update" check
		if !useLuminaSource && address != "vDOT" && address != "vASTR" {
			// check coingecko before sending out an update transaction
			cgPrice, err := getCoingeckoPrice(coingeckoName, coingeckoApiKey)
			if err != nil {
				return oldPrice, err
			}
			if cgPrice == 0.0 {
				log.Printf("Error! Coingecko API returned price 0.0.")
				return oldPrice, nil
			}
			if (math.Abs(cgPrice-rawQ.Price) / cgPrice) > 0.2 {
				// Error case, stop transaction from happening
				log.Printf("Error! Price %f for asset %s-%s out of coingecko range %f.", rawQ.Price, blockchain, address, cgPrice)
				return oldPrice, nil
			}
			log.Printf("Price %f for asset %s-%s in coingecko range %f.", rawQ.Price, blockchain, address, cgPrice)
		} else if oldPrice != 0.0 && (address == "vDOT" || address == "vASTR") {
			// Check if newPrice is >= 20% away from oldPrice
			if newPrice > oldPrice*1.2 || newPrice < oldPrice*0.8 {
				// Get coingecko price of the asset and use this to update the oracle
				log.Printf("Error! Asset %s was out of previous deviation check, using Coingecko price for the update", address)
				cgPrice, err := getCoingeckoPrice(coingeckoName, coingeckoApiKey)
				if err != nil {
					return oldPrice, err
				}
				if cgPrice == 0.0 {
					log.Printf("Error! Coingecko API returned price 0.0.")
					return oldPrice, nil
				}
				rawQ.Price = cgPrice
			}
		}

		err = updateQuotation(rawQ, auth, contract, conn, chainId)
		if err != nil {
			log.Fatalf("Failed to update DIA Oracle: %v", err)
			return oldPrice, err
		}
		return newPrice, nil
	}

	return oldPrice, nil
}

func deployOrBindContract(deployedContract string, conn *ethclient.Client, auth *bind.TransactOpts, contract **diaOracleServiceV2.DIAOracleV2) error {
	var err error
	if deployedContract != "" {
		*contract, err = diaOracleServiceV2.NewDIAOracleV2(common.HexToAddress(deployedContract), conn)
		if err != nil {
			return err
		}
	} else {
		// deploy contract
		var addr common.Address
		var tx *types.Transaction
		addr, tx, *contract, err = diaOracleServiceV2.DeployDIAOracleV2(auth, conn)
		if err != nil {
			log.Fatalf("could not deploy contract: %v", err)
			return err
		}
		log.Printf("Contract pending deploy: 0x%x\n", addr)
		log.Printf("Transaction waiting to be mined: 0x%x\n\n", tx.Hash())
		time.Sleep(180000 * time.Millisecond)
	}
	return nil
}

func updateQuotation(quotation *models.Quotation, auth *bind.TransactOpts, contract *diaOracleServiceV2.DIAOracleV2, conn *ethclient.Client, chainId int64) error {
	symbol := quotation.Symbol + "/USD"
	price := quotation.Price
	timestamp := time.Now().Unix()
	err := updateOracle(conn, contract, auth, symbol, int64(price*100000000), timestamp, chainId)
	if err != nil {
		log.Fatalf("Failed to update Oracle: %v", err)
		return err
	}

	return nil
}

func updateOracle(
	client *ethclient.Client,
	contract *diaOracleServiceV2.DIAOracleV2,
	auth *bind.TransactOpts,
	key string,
	value int64,
	timestamp int64,
	chainId int64) error {

	gasPrice, err := client.SuggestGasPrice(context.Background())
	if chainId == 592 || chainId == 336 { //Astar and Shiden need their own gas oracle
		gasPrice, err = getGasSuggestion(chainId)
	}
	if err != nil {
		log.Fatal(err)
	}

	// Get 110% of the gas price
	fmt.Println(gasPrice)
	fGas := new(big.Float).SetInt(gasPrice)
	fGas.Mul(fGas, big.NewFloat(1.1))
	gasPrice, _ = fGas.Int(nil)
	fmt.Println(gasPrice)
	// Write values to smart contract
	tx, err := contract.SetValue(&bind.TransactOpts{
		From:     auth.From,
		Signer:   auth.Signer,
		GasLimit: 1000725,
		GasPrice: gasPrice,
	}, key, big.NewInt(value), big.NewInt(timestamp))
	if err != nil {
		return err
	}
	fmt.Println(tx.GasPrice())
	log.Printf("key: %s\n", key)
	log.Printf("nonce: %d\n", tx.Nonce())
	log.Printf("gas price: %d\n", tx.GasPrice())
	log.Printf("Tx To: %s\n", tx.To().String())
	log.Printf("Tx Hash: 0x%x\n", tx.Hash())
	return nil
}

func getGasSuggestion(chainId int64) (*big.Int, error) {
	chainName := "shiden"
	if chainId == 592 {
		chainName = "astar"
	}
	response, err := http.Get("https://gas.astar.network/api/gasnow?network=" + chainName)
	if err != nil {
		return nil, err
	}

	defer response.Body.Close()
	if 200 != response.StatusCode {
		return nil, fmt.Errorf("Error on astar gasstation with return code %d", response.StatusCode)
	}
	contents, err := ioutil.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}

	gasSuggestion := gjson.Get(string(contents), "data.fast")
	retval := big.NewInt(gasSuggestion.Int())

	return retval, nil
}

// loadMetaConfig reads DIAOracleV3Meta's currently configured methodology,
// timeout, and threshold, so getValueByConfig can reuse them unchanged and only
// override windowSize.
func loadMetaConfig() error {
	var methodologyResult []interface{}
	if err := diaOracleV3MetaContract.Call(&bind.CallOpts{}, &methodologyResult, "priceMethodology"); err != nil {
		return err
	}
	metaMethodology = methodologyResult[0].(common.Address)

	var timeoutResult []interface{}
	if err := diaOracleV3MetaContract.Call(&bind.CallOpts{}, &timeoutResult, "getTimeoutSeconds"); err != nil {
		return err
	}
	metaTimeoutSeconds = timeoutResult[0].(*big.Int)

	var thresholdResult []interface{}
	if err := diaOracleV3MetaContract.Call(&bind.CallOpts{}, &thresholdResult, "getThreshold"); err != nil {
		return err
	}
	metaThreshold = thresholdResult[0].(*big.Int)

	return nil
}

// getMetaValue reads symbol+"/USD" from DIAOracleV3Meta with a widened window
// size (~4 minutes of history, see guardedValWindowSize), approximating the
// lookback window the old GQL query used.
func getMetaValue(symbol string) (float64, error) {
	var result []interface{}
	err := diaOracleV3MetaContract.Call(&bind.CallOpts{}, &result, "getValueByConfig", symbol+"/USD", big.NewInt(guardedValWindowSize), metaMethodology, metaTimeoutSeconds, metaThreshold)
	if err != nil {
		return 0.0, err
	}
	value := result[0].(*big.Int)
	price, _ := new(big.Float).Quo(new(big.Float).SetInt(value), big.NewFloat(METAVALUE_DECIMALS)).Float64()
	return price, nil
}

// getIntentValue reads the latest signed OracleUpdate intent for symbol+"/USD"
// from OracleIntentRegistry.
func getIntentValue(symbol string) (float64, error) {
	return getIntentValueByKey(symbol + "/USD")
}

// getIntentValueByKey reads the latest signed OracleUpdate intent for key
// from OracleIntentRegistry. Unlike getIntentValue, key is used as-is: vDOT
// and vASTR are registered under their bare symbol, without a "/USD" suffix.
func getIntentValueByKey(key string) (float64, error) {
	var out []interface{}
	if err := oracleIntentRegistryContract.Call(&bind.CallOpts{}, &out, "getLatestIntentByType", oracleIntentType, key); err != nil {
		return 0.0, err
	}
	intent := *abi.ConvertType(out[0], new(oracleIntent)).(*oracleIntent)
	price, _ := new(big.Float).Quo(new(big.Float).SetInt(intent.Price), big.NewFloat(METAVALUE_DECIMALS)).Float64()
	return price, nil
}

func getCoingeckoPrice(assetName, coingeckoApiKey string) (float64, error) {
	url := "https://pro-api.coingecko.com/api/v3/simple/price?ids=" + assetName + "&vs_currencies=usd&x_cg_pro_api_key=" + coingeckoApiKey
	response, err := http.Get(url)
	if err != nil {
		return 0.0, err
	}

	defer response.Body.Close()
	if 200 != response.StatusCode {
		return 0.0, fmt.Errorf("Error on coingecko API call with return code %d", response.StatusCode)
	}

	contents, err := ioutil.ReadAll(response.Body)
	if err != nil {
		return 0.0, err
	}
	price := gjson.Get(string(contents), assetName+".usd").Float()
	return price, nil
}

func getFairPriceFromDia(symbol string) (float64, error) {
	response, err := http.Get(diaBaseUrl + "/xlsd/bifrost/" + symbol)
	if err != nil {
		return 0.0, err
	}

	defer response.Body.Close()
	if 200 != response.StatusCode {
		return 0.0, fmt.Errorf("Error on dia api with return code %d", response.StatusCode)
	}
	contents, err := ioutil.ReadAll(response.Body)
	if err != nil {
		return 0.0, err
	}

	result := gjson.ParseBytes(contents)
	fairPriceResult := result.Get("FairPrice")
	if !fairPriceResult.Exists() {
		return 0.0, fmt.Errorf("no fair price for %s in dia api response", symbol)
	}
	fairPrice := fairPriceResult.Float()

	// Staleness check: TimeStamp is unix time in milliseconds.
	timestamp := result.Get("TimeStamp")
	if !timestamp.Exists() {
		return 0.0, fmt.Errorf("missing timestamp for %s in dia api response", symbol)
	}
	priceTime := time.UnixMilli(timestamp.Int())
	if age := time.Since(priceTime); fairPriceStalenessTimeout > 0 && age > fairPriceStalenessTimeout {
		return 0.0, fmt.Errorf("fair price for %s is stale: last update %s (%s ago), timeout %s", symbol, priceTime.UTC().Format(time.RFC3339), age.Round(time.Second), fairPriceStalenessTimeout)
	}

	return fairPrice, nil
}
