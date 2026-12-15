package domain

import (
	"fmt"

	"github.com/ethereum/go-ethereum/common"
)

// ActivityLookupKind is which address of a bridge an activity lookup matches: the activity
// endpoints list the bridges of one address, and a bridge carries two addresses a caller may
// mean by "my bridges" — the direct caller of the bridge contract (from_address) and the signer
// of the transaction (txn_sender, tx.from). They only differ for a bridge sent through an
// intermediate contract (e.g. a token contract that calls bridgeAsset on the user's behalf: its
// from_address is the contract, its txn_sender the user's EOA), or through a relayer / smart
// account bundler (its txn_sender is the relayer, not the user)
type ActivityLookupKind string

const (
	// ActivityLookupFrom matches the bridge's from_address (GET /activity/from/{from_address}):
	// the address that called the bridge contract, as the bridge service reports it
	ActivityLookupFrom ActivityLookupKind = "from"
	// ActivityLookupTxnSender matches the bridge's txn_sender (GET /activity/txn_sender/{txn_sender}):
	// the EOA that signed the bridge transaction (tx.from)
	ActivityLookupTxnSender ActivityLookupKind = "txn_sender"
)

// Valid reports whether k is one of the known lookup kinds
func (k ActivityLookupKind) Valid() bool {
	return k == ActivityLookupFrom || k == ActivityLookupTxnSender
}

// ActivityOwner identifies one supervised activity lookup: which address of a bridge it matches
// (Kind) and the address itself. It is the identity of everything the activity subsystem keeps
// per lookup — cached entries, revision, readiness, warnings, the sticky includeTracking flag,
// waiters, refresh locks, last access and idle pruning, flush_cache — so the same address looked
// up as from_address and as txn_sender is two independent owners that never share any of it.
// Comparable: usable as a map key
type ActivityOwner struct {
	// Kind is which address of a bridge this lookup matches
	Kind ActivityLookupKind
	// Address is the address looked up
	Address common.Address
}

// FromOwner is the owner of the from_address lookup of addr (GET /activity/from/{addr})
func FromOwner(addr common.Address) ActivityOwner {
	return ActivityOwner{Kind: ActivityLookupFrom, Address: addr}
}

// TxnSenderOwner is the owner of the txn_sender lookup of addr (GET /activity/txn_sender/{addr})
func TxnSenderOwner(addr common.Address) ActivityOwner {
	return ActivityOwner{Kind: ActivityLookupTxnSender, Address: addr}
}

// String is "kind:address", for logs and error messages
func (o ActivityOwner) String() string {
	return fmt.Sprintf("%s:%s", o.Kind, o.Address.Hex())
}
