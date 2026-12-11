-- +migrate Down
-- Back to one activity lookup per address (PRIMARY KEY (from_address)): only the "from" rows fit
-- that key, the "txn_sender" ones are dropped — these tables are a cache, an older binary has no
-- txn_sender lookup to serve them to anyway. Same renaming dance as the Up migration below: the
-- tables are renamed out of the way first, so the recreated ones end up with exactly the schema
-- bridgetracker0002..0009 built.
DROP INDEX idx_activity_address_last_access;
DROP INDEX idx_activity_bridge_from_address_status;
DROP INDEX idx_activity_bridge_from_address_timestamp;
DROP INDEX idx_activity_bridge_page;
ALTER TABLE activity_bridge RENAME TO activity_bridge_0010;
ALTER TABLE activity_address RENAME TO activity_address_0010;

CREATE TABLE activity_address (
    from_address     VARCHAR NOT NULL,
    schema_version   INTEGER NOT NULL,
    updated_at       BIGINT NOT NULL,
    last_access      BIGINT NOT NULL,
    scan_state       BLOB NOT NULL,
    include_tracking INTEGER NOT NULL DEFAULT 0,
    last_warnings    BLOB,
    refreshed        INTEGER NOT NULL DEFAULT 0,
    generation       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (from_address)
);
CREATE TABLE activity_bridge (
    global_index         VARCHAR NOT NULL,
    from_address         VARCHAR NOT NULL REFERENCES activity_address(from_address) ON DELETE CASCADE,
    schema_version       INTEGER NOT NULL,
    origin_network_id    INTEGER NOT NULL,
    deposit_count        INTEGER NOT NULL,
    destination_network  INTEGER NOT NULL,
    tx_hash              VARCHAR NOT NULL,
    claim_status         VARCHAR NOT NULL,
    tracker_claim_status VARCHAR NOT NULL,
    block_timestamp      BIGINT NOT NULL,
    created_at           BIGINT NOT NULL,
    updated_at           BIGINT NOT NULL,
    data                 BLOB NOT NULL,
    revision_hash        BLOB,
    gi_sort              VARCHAR NOT NULL DEFAULT '',
    PRIMARY KEY (from_address, origin_network_id, deposit_count)
);
INSERT INTO activity_address
    (from_address, schema_version, updated_at, last_access, scan_state, include_tracking, last_warnings,
     refreshed, generation)
SELECT from_address, schema_version, updated_at, last_access, scan_state, include_tracking, last_warnings,
       refreshed, generation
  FROM activity_address_0010 WHERE lookup_kind = 'from';
INSERT INTO activity_bridge
    (global_index, from_address, schema_version, origin_network_id, deposit_count, destination_network,
     tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at, data, revision_hash,
     gi_sort)
SELECT global_index, from_address, schema_version, origin_network_id, deposit_count, destination_network,
       tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at, data, revision_hash,
       gi_sort
  FROM activity_bridge_0010 WHERE lookup_kind = 'from';
-- the child first: dropping a parent still referenced would cascade into it
DROP TABLE activity_bridge_0010;
DROP TABLE activity_address_0010;

CREATE INDEX idx_activity_address_last_access ON activity_address (last_access);
CREATE INDEX idx_activity_bridge_from_address_status
    ON activity_bridge (from_address, tracker_claim_status);
CREATE INDEX idx_activity_bridge_from_address_timestamp
    ON activity_bridge (from_address, block_timestamp);
CREATE INDEX idx_activity_bridge_page ON activity_bridge
    (from_address, created_at DESC, gi_sort DESC, origin_network_id DESC, deposit_count DESC,
     schema_version, tracker_claim_status);

-- +migrate Up
-- lookup_kind: which address of a bridge an activity lookup matches (domain.ActivityLookupKind):
-- 'from' for GET /activity/from/{from_address} (the bridge's from_address), 'txn_sender' for
-- GET /activity/txn_sender/{txn_sender} (the bridge's txn_sender, tx.from). It joins the key of
-- both tables, so the same address looked up through both endpoints is two independent owners
-- (domain.ActivityOwner) that share no row: entries, revision, readiness, warnings,
-- include_tracking, last access and flush_cache are all per (lookup_kind, from_address). The
-- from_address column keeps its name: for a 'txn_sender' row it holds the txn_sender looked up.
-- Every existing row was written for GET /activity/from/ and becomes a 'from' row, still served to
-- that endpoint as it was.
--
-- SQLite cannot alter a primary key, so both tables are rebuilt with every column they have today
-- (bridgetracker0002..0007; activity_bridge's revision_hash and gi_sort included) and their rows
-- copied over. The old tables are renamed out of the way first (renaming activity_address also
-- rewrites activity_bridge's foreign key to follow it) and their indexes dropped, so the new tables
-- and indexes take the final names directly. The old child table is dropped before the old parent:
-- with foreign keys on, dropping a parent still referenced deletes (and cascades) its rows. The new
-- tables only reference each other, so nothing is deleted from them.
DROP INDEX idx_activity_address_last_access;
DROP INDEX idx_activity_bridge_from_address_status;
DROP INDEX idx_activity_bridge_from_address_timestamp;
DROP INDEX idx_activity_bridge_page;
ALTER TABLE activity_bridge RENAME TO activity_bridge_0009;
ALTER TABLE activity_address RENAME TO activity_address_0009;

-- activity_address: one row per owner, see bridgetracker0002.sql..0004.sql for the other columns
CREATE TABLE activity_address (
    lookup_kind      VARCHAR NOT NULL DEFAULT 'from', -- 'from' | 'txn_sender'
    from_address     VARCHAR NOT NULL,                -- the address looked up (the txn_sender for 'txn_sender')
    schema_version   INTEGER NOT NULL,
    updated_at       BIGINT NOT NULL,
    last_access      BIGINT NOT NULL,
    scan_state       BLOB NOT NULL,
    include_tracking INTEGER NOT NULL DEFAULT 0,
    last_warnings    BLOB,
    refreshed        INTEGER NOT NULL DEFAULT 0,
    generation       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (lookup_kind, from_address)
);

-- activity_bridge: one row per owner and bridge, see bridgetracker0002.sql and 0005..0007 for the
-- other columns
CREATE TABLE activity_bridge (
    global_index         VARCHAR NOT NULL,
    lookup_kind          VARCHAR NOT NULL DEFAULT 'from',
    from_address         VARCHAR NOT NULL,
    schema_version       INTEGER NOT NULL,
    origin_network_id    INTEGER NOT NULL,
    deposit_count        INTEGER NOT NULL,
    destination_network  INTEGER NOT NULL,
    tx_hash              VARCHAR NOT NULL,
    claim_status         VARCHAR NOT NULL,
    tracker_claim_status VARCHAR NOT NULL,
    block_timestamp      BIGINT NOT NULL,
    created_at           BIGINT NOT NULL,
    updated_at           BIGINT NOT NULL,
    data                 BLOB NOT NULL,
    revision_hash        BLOB,
    gi_sort              VARCHAR NOT NULL DEFAULT '',
    PRIMARY KEY (lookup_kind, from_address, origin_network_id, deposit_count),
    FOREIGN KEY (lookup_kind, from_address) REFERENCES activity_address (lookup_kind, from_address)
        ON DELETE CASCADE
);

INSERT INTO activity_address
    (lookup_kind, from_address, schema_version, updated_at, last_access, scan_state, include_tracking,
     last_warnings, refreshed, generation)
SELECT 'from', from_address, schema_version, updated_at, last_access, scan_state, include_tracking,
       last_warnings, refreshed, generation
  FROM activity_address_0009;
INSERT INTO activity_bridge
    (global_index, lookup_kind, from_address, schema_version, origin_network_id, deposit_count,
     destination_network, tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at,
     data, revision_hash, gi_sort)
SELECT global_index, 'from', from_address, schema_version, origin_network_id, deposit_count,
       destination_network, tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at,
       data, revision_hash, gi_sort
  FROM activity_bridge_0009;
DROP TABLE activity_bridge_0009;
DROP TABLE activity_address_0009;

-- the same indexes as before, the owner's lookup_kind leading wherever from_address led
CREATE INDEX idx_activity_address_last_access ON activity_address (last_access);
CREATE INDEX idx_activity_bridge_from_address_status
    ON activity_bridge (lookup_kind, from_address, tracker_claim_status);
CREATE INDEX idx_activity_bridge_from_address_timestamp
    ON activity_bridge (lookup_kind, from_address, block_timestamp);
CREATE INDEX idx_activity_bridge_page ON activity_bridge
    (lookup_kind, from_address, created_at DESC, gi_sort DESC, origin_network_id DESC, deposit_count DESC,
     schema_version, tracker_claim_status);
