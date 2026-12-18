import { describe, expect, it } from 'vitest';

import { parseConfigOrThrow } from './configValidator.mjs';

const chain = (overrides = {}) => ({
  id: 1,
  name: 'Chain',
  rpcUrl: 'https://rpc.example',
  explorerUrl: 'https://explorer.example',
  currency: { name: 'Ether', symbol: 'ETH', decimals: 18 },
  iconUrl: 'https://icon.example/icon.svg',
  networkId: 0,
  isTestnet: true,
  etaL1Minutes: 1,
  etaL2Minutes: 1,
  ...overrides
});

// Minimal config satisfying jsonConfigSchema + the pre-existing semantic
// checks (>=1 chain, an enabled mode with >=2 chainKeys, a config for the
// default mode). Callers mutate `chains`/`appModes.configs.devnet` per test.
// devnet uses the single-proxy `aggkitProxy` form -- the only form the schema
// accepts as of this config surface cleanup (the per-network `aggkitBridgeApis`
// map has been removed; see configSchema.mjs's comment on aggkitProxySchema).
const buildConfig = () => ({
  walletConnect: { projectId: 'test-project-id' },
  externalLinks: { privacyPolicy: '', termsOfUse: '', contactSupport: '' },
  chains: {
    DEVNET_L1: chain({ id: 271828, name: 'Devnet L1', networkId: 0 }),
    DEVNET_L2_001: chain({ id: 20201, name: 'Devnet L2-001', networkId: 1 }),
    DEVNET_L2_002: chain({ id: 20202, name: 'Devnet L2-002', networkId: 2 })
  },
  appModes: {
    default: 'devnet',
    configs: {
      devnet: {
        label: 'Devnet',
        bridgeAddress: '0xC8cbEBf950B9Df44d987c8619f092beA980fF038',
        etaL1Minutes: 1,
        etaL2Minutes: 1,
        aggkitProxy: 'https://aggkit-proxy.example/aggkitapi',
        chainKeys: ['DEVNET_L1', 'DEVNET_L2_001', 'DEVNET_L2_002'],
        defaultFromChainKey: 'DEVNET_L1',
        defaultToChainKey: 'DEVNET_L2_001'
      }
    }
  }
});

describe('parseConfigOrThrow — aggkitProxy (the only supported aggkit backend field)', () => {
  it('passes for a well-formed config using aggkitProxy', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes for a mode with aggkitProxy omitted entirely (the "not yet configured" escape hatch)', () => {
    const config = buildConfig();
    delete config.appModes.configs.devnet.aggkitProxy;

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects the removed per-network aggkitBridgeApis map as an unrecognized key (.strict())', () => {
    const config = buildConfig();
    // The map form used to be a genuinely supported, mutually-exclusive
    // alternative to aggkitProxy. It has been removed from the schema
    // entirely: this proves it, rather than assuming it, so a future
    // accidental re-add would be caught here.
    config.appModes.configs.devnet.aggkitBridgeApis = {
      1: 'https://aggkit.example/1',
      2: 'https://aggkit.example/2'
    };

    expect(() => parseConfigOrThrow(config)).toThrow(/Unrecognized key: "aggkitBridgeApis"/);
  });

  it('rejects a non-http(s) aggkitProxy URL scheme', () => {
    const config = buildConfig();
    config.appModes.configs.devnet.aggkitProxy = 'javascript:alert(1)';

    expect(() => parseConfigOrThrow(config)).toThrow(/schema validation failed/);
  });

  it('accepts an origin-relative aggkitProxy path', () => {
    const config = buildConfig();
    config.appModes.configs.devnet.aggkitProxy = '/aggkitapi';

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });
});

// D0e: walletConnect.projectId is REQUIRED (not `.optional()`) so a
// config.json missing it fails loudly, matching the entrypoint.sh jq
// structural check's added requirement -- see docs/docker.md and
// app/config.ts's getWalletConnectProjectId.
describe('parseConfigOrThrow — walletConnect.projectId (required, D0e)', () => {
  it('passes for a well-formed config with walletConnect.projectId set', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('rejects a config missing the walletConnect field entirely', () => {
    const config = buildConfig();
    delete config.walletConnect;

    expect(() => parseConfigOrThrow(config)).toThrow(/walletConnect/);
  });

  it('rejects a config with an empty walletConnect.projectId', () => {
    const config = buildConfig();
    config.walletConnect.projectId = '';

    expect(() => parseConfigOrThrow(config)).toThrow(/walletConnect\.projectId/);
  });

  it('rejects a config with walletConnect.projectId of the wrong type', () => {
    const config = buildConfig();
    config.walletConnect.projectId = 12345;

    expect(() => parseConfigOrThrow(config)).toThrow(/walletConnect\.projectId/);
  });

  it('rejects an unrecognized key under walletConnect (.strict())', () => {
    const config = buildConfig();
    config.walletConnect.extraField = 'unexpected';

    expect(() => parseConfigOrThrow(config)).toThrow(/Unrecognized key: "extraField"/);
  });
});

describe('parseConfigOrThrow — chainKeys / default-chain-key checks (unaffected by the aggkitProxy migration)', () => {
  it('throws when chainKeys lists the same chain key twice', () => {
    const config = buildConfig();
    config.appModes.configs.devnet.chainKeys.push('DEVNET_L1');

    expect(() => parseConfigOrThrow(config)).toThrow(
      /appModes\.configs\.devnet\.chainKeys: duplicate chain keys are not allowed/
    );
  });

  it('throws when chainKeys references a chain key absent from chains', () => {
    const config = buildConfig();
    config.appModes.configs.devnet.chainKeys.push('NONEXISTENT');

    expect(() => parseConfigOrThrow(config)).toThrow(
      /appModes\.configs\.devnet\.chainKeys: chain key "NONEXISTENT" does not exist in chains/
    );
  });

  it('throws when defaultFromChainKey is not one of chainKeys', () => {
    const config = buildConfig();
    config.appModes.configs.devnet.defaultFromChainKey = 'DEVNET_L2_002';
    config.appModes.configs.devnet.chainKeys = ['DEVNET_L1', 'DEVNET_L2_001'];

    expect(() => parseConfigOrThrow(config)).toThrow(
      /appModes\.configs\.devnet\.defaultFromChainKey: "DEVNET_L2_002" must be listed in chainKeys/
    );
  });
});

describe('parseConfigOrThrow — chains<->map and duplicate-networkId checks no longer guard anything (by design)', () => {
  it('two non-L1 chains sharing a networkId is NOT rejected once neither uses the map form -- there is no check left to catch it', () => {
    // This is the documented consequence of removing aggkitBridgeApis
    // entirely (see docs/config.md): the chains<->map cross-check and the
    // duplicate-networkId check only ever applied to the map form. With that
    // form gone, nothing in this validator inspects networkId agreement for
    // aggkitProxy mode at all -- a single proxy fronts every network by
    // construction, so there is no per-chain key agreement left to check.
    const config = buildConfig();
    config.chains.DEVNET_L2_002.networkId = 1; // same as DEVNET_L2_001

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });
});

describe('parseConfigOrThrow — chains.<key>.currency.address (optional native-currency address override)', () => {
  it('passes when currency.address is omitted', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes when currency.address is a well-formed address', () => {
    const config = buildConfig();
    config.chains.DEVNET_L1.currency = {
      ...config.chains.DEVNET_L1.currency,
      address: '0x0000003f0000003F0000003F0000003f0000003f'
    };

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects a malformed currency.address', () => {
    const config = buildConfig();
    config.chains.DEVNET_L1.currency = {
      ...config.chains.DEVNET_L1.currency,
      address: 'not-an-address'
    };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });
});

describe('parseConfigOrThrow — chains.<key>.currency.wethToken (optional displayed-balance override)', () => {
  it('passes when currency.wethToken is omitted', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes when currency.wethToken is a well-formed address', () => {
    const config = buildConfig();
    config.chains.DEVNET_L1.currency = {
      ...config.chains.DEVNET_L1.currency,
      wethToken: '0x0000003f0000003F0000003F0000003f0000003f'
    };

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects a malformed currency.wethToken', () => {
    const config = buildConfig();
    config.chains.DEVNET_L1.currency = {
      ...config.chains.DEVNET_L1.currency,
      wethToken: 'not-an-address'
    };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });
});

describe('parseConfigOrThrow — chains.<key>.gasToken (optional native gas token description)', () => {
  it('passes when gasToken is omitted', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes when gasToken is a well-formed { symbol, decimals }', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.gasToken = { symbol: 'tTJR', decimals: 18 };

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects a gasToken without decimals', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.gasToken = { symbol: 'tTJR' };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects a gasToken with an empty symbol', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.gasToken = { symbol: ' ', decimals: 18 };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects negative or non-integer gasToken decimals', () => {
    for (const decimals of [-1, 1.5, '18']) {
      const config = buildConfig();
      config.chains.DEVNET_L2_001.gasToken = { symbol: 'tTJR', decimals };

      expect(() => parseConfigOrThrow(config)).toThrow();
    }
  });

  it('rejects unknown keys inside gasToken (strict)', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.gasToken = { symbol: 'tTJR', decimals: 18, name: 'Tajir' };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects gasToken nested inside currency instead of at chain level', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.currency = {
      ...config.chains.DEVNET_L2_001.currency,
      gasToken: { symbol: 'tTJR', decimals: 18 }
    };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });
});

describe('parseConfigOrThrow — chains.<key>.nativeBridgeURL (optional native-bridge advisory)', () => {
  it('passes when nativeBridgeURL is omitted', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes when nativeBridgeURL is a well-formed http(s) URL', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.nativeBridgeURL = 'https://bridge.example.com';

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects a non-http(s) nativeBridgeURL scheme', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.nativeBridgeURL = 'javascript:alert(1)';

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects a malformed nativeBridgeURL', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.nativeBridgeURL = 'not-a-url';

    expect(() => parseConfigOrThrow(config)).toThrow();
  });
});

describe('parseConfigOrThrow — chains.<key>.autoclaim (optional per-chain autoclaim override)', () => {
  it('passes when autoclaim is omitted', () => {
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('passes with a partial per-route override', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.autoclaim = {
      l1_to_l2: { expectedAutoclaim: false },
      l2_to_l2: { expectedAutoclaim: true, waitForAutoclaimMs: 120000 }
    };

    expect(() => parseConfigOrThrow(config)).not.toThrow();
  });

  it('rejects an unknown route key', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.autoclaim = { l1_to_l3: { expectedAutoclaim: true } };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects a route override without expectedAutoclaim', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.autoclaim = { l1_to_l2: { waitForAutoclaimMs: 1000 } };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });

  it('rejects a negative waitForAutoclaimMs', () => {
    const config = buildConfig();
    config.chains.DEVNET_L2_001.autoclaim = {
      l1_to_l2: { expectedAutoclaim: true, waitForAutoclaimMs: -1 }
    };

    expect(() => parseConfigOrThrow(config)).toThrow();
  });
});

describe('parseConfigOrThrow — logoBadge (optional)', () => {
  it('accepts a config with logoBadge, with an empty string, or without it', () => {
    expect(() => parseConfigOrThrow({ ...buildConfig(), logoBadge: 'MAINNET' })).not.toThrow();
    expect(() => parseConfigOrThrow({ ...buildConfig(), logoBadge: '' })).not.toThrow();
    expect(() => parseConfigOrThrow(buildConfig())).not.toThrow();
  });

  it('rejects a non-string or too long logoBadge', () => {
    expect(() => parseConfigOrThrow({ ...buildConfig(), logoBadge: 5 })).toThrow();
    expect(() => parseConfigOrThrow({ ...buildConfig(), logoBadge: 'x'.repeat(17) })).toThrow();
  });
});
