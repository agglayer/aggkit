package claimer

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"github.com/ethereum/go-ethereum/common"
)

// Message decoders: how the claimer reads the metadata of a Message exit (bridgeMessage). A message route
// (messageroute.go) only says WHEN a message is decoded (its origin and destination); the decoder named by
// the route says HOW. Each decoder has a fixed metadata format, hard-coded here: a new format is a new
// decoder, not a configuration option.

// MessageDecoderBeneficiaryAmount decodes the metadata of Circle's USDC.e bridge messages (BuildOnPolygon/
// usdc-lxly): ZkMinterBurner on the L2 calls bridgeMessage(0, L1Escrow, _, abi.encode(beneficiary, amount)),
// and L1Escrow.onMessageReceived pays amount of L1 USDC to beneficiary. It is the format of the payouts of
// the zkEVM sunset's USDC.e recovery.
const MessageDecoderBeneficiaryAmount = "beneficiary-amount"

const (
	abiWordSize       = 32
	abiAddressPadding = abiWordSize - common.AddressLength
	// beneficiaryAmountBytes is the size of abi.encode(address, uint256): two words.
	beneficiaryAmountBytes = 2 * abiWordSize
)

// decodedMetadata is what a message decoder reads from the metadata: who is paid and how much.
type decodedMetadata struct {
	beneficiary common.Address
	amount      *big.Int
}

// messageDecoder decodes the metadata of a Message exit. It fails when the metadata does not follow its
// format: the exit is then served undecoded.
type messageDecoder func(metadata []byte) (decodedMetadata, error)

// messageDecoders are the decoders a message route can name (MessageRoute.Decoder).
var messageDecoders = map[string]messageDecoder{
	MessageDecoderBeneficiaryAmount: decodeBeneficiaryAmount,
}

// lookupMessageDecoder returns the decoder with that name, or an error listing the supported ones.
func lookupMessageDecoder(name string) (messageDecoder, error) {
	if d, ok := messageDecoders[name]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("unknown decoder %q (supported: %v)", name, supportedMessageDecoders())
}

// supportedMessageDecoders returns the names of the decoders, sorted.
func supportedMessageDecoders() []string {
	names := make([]string, 0, len(messageDecoders))
	for name := range messageDecoders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// decodeBeneficiaryAmount decodes abi.encode(address beneficiary, uint256 amount)
// (MessageDecoderBeneficiaryAmount). It is strict: exactly two words, and the 12 bytes that pad the address
// must be zero (as Solidity's abi.decode requires).
func decodeBeneficiaryAmount(metadata []byte) (decodedMetadata, error) {
	if len(metadata) != beneficiaryAmountBytes {
		return decodedMetadata{}, fmt.Errorf("metadata is %d bytes, want %d", len(metadata), beneficiaryAmountBytes)
	}
	for _, b := range metadata[:abiAddressPadding] {
		if b != 0 {
			return decodedMetadata{}, errors.New("the address word has non-zero padding")
		}
	}
	return decodedMetadata{
		beneficiary: common.BytesToAddress(metadata[abiAddressPadding:abiWordSize]),
		amount:      new(big.Int).SetBytes(metadata[abiWordSize:]),
	}, nil
}
