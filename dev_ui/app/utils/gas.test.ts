import type { AppChain } from '@/app/types/appMode';

import { describe, expect, it } from 'vitest';

import {
  GENERIC_GAS_TOKEN_LABEL,
  getGasToken,
  getBridgeGasFailureMessage,
  getGasBalanceLabel,
  getGasBalanceMessage,
  getInsufficientClaimGasMessage,
  getNativeBridgeAdvisory,
  hasCustomGasToken,
  isGasInsufficient
} from './gas';

const ZERO_ADDRESS = '0x0000000000000000000000000000000000000000';
const WETH_ADDRESS = '0x0000003f0000003F0000003F0000003f0000003f';

const makeChain = (
  overrides: { wethToken?: string; gasToken?: AppChain['gasToken']; name?: string } = {}
) => ({
  name: overrides.name ?? 'Example Chain',
  gasToken: overrides.gasToken,
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: overrides.wethToken ?? ZERO_ADDRESS
  }
});

describe('hasCustomGasToken', () => {
  it('is false when currency.wethToken is the zero address', () => {
    expect(hasCustomGasToken(makeChain())).toBe(false);
  });

  it('is true when currency.wethToken is a non-zero address', () => {
    expect(hasCustomGasToken(makeChain({ wethToken: WETH_ADDRESS }))).toBe(true);
  });
});

describe('getGasToken — symbol fallback', () => {
  it('uses gasToken when the chain declares one', () => {
    const chain = makeChain({
      wethToken: WETH_ADDRESS,
      gasToken: { symbol: 'tTJR', decimals: 18 }
    });
    expect(getGasToken(chain)).toEqual({ symbol: 'tTJR', decimals: 18 });
  });

  it('prefers gasToken over currency even on a standard chain', () => {
    const chain = makeChain({ gasToken: { symbol: 'GAS', decimals: 6 } });
    expect(getGasToken(chain)).toEqual({ symbol: 'GAS', decimals: 6 });
  });

  it('falls back to currency when gasToken is absent and wethToken is not set', () => {
    expect(getGasToken(makeChain())).toEqual({ symbol: 'ETH', decimals: 18 });
  });

  it('has no symbol when gasToken is absent and wethToken is set (currency describes WETH)', () => {
    expect(getGasToken(makeChain({ wethToken: WETH_ADDRESS })).symbol).toBeUndefined();
  });
});

describe('getGasBalanceMessage', () => {
  const tajir = makeChain({
    name: 'tajir-testnet',
    wethToken: WETH_ADDRESS,
    gasToken: { symbol: 'tTJR', decimals: 18 }
  });

  it("states the wallet's balance, the gas token symbol and the chain", () => {
    expect(getGasBalanceMessage(tajir, BigInt(0))).toBe(
      'You have 0 tTJR on tajir-testnet to pay for gas'
    );
    expect(getGasBalanceMessage(tajir, BigInt(10) ** BigInt(14))).toBe(
      'You have 0.0001 tTJR on tajir-testnet to pay for gas'
    );
  });

  it('formats the balance with the gas token decimals', () => {
    const chain = makeChain({ name: 'Six', gasToken: { symbol: 'GAS', decimals: 6 } });
    expect(getGasBalanceMessage(chain, BigInt(1_500_000))).toBe(
      'You have 1.5 GAS on Six to pay for gas'
    );
  });

  it('does not round a tiny balance down to 0', () => {
    expect(getGasBalanceMessage(tajir, BigInt(1))).toMatch(/^You have < 0[.,]000001 tTJR on /);
  });

  it('uses the currency symbol on a standard chain', () => {
    expect(getGasBalanceMessage(makeChain({ name: 'Sepolia' }), BigInt(0))).toBe(
      'You have 0 ETH on Sepolia to pay for gas'
    );
  });

  it('uses the generic wording on a custom gas token chain without gasToken', () => {
    const chain = makeChain({ name: 'tajir-testnet', wethToken: WETH_ADDRESS });
    expect(getGasBalanceMessage(chain, BigInt(0))).toBe(
      `You have 0 of ${GENERIC_GAS_TOKEN_LABEL} on tajir-testnet to pay for gas`
    );
  });
});

describe('getInsufficientClaimGasMessage', () => {
  it("states the wallet's balance on the destination chain", () => {
    const chain = makeChain({
      name: 'tajir-testnet',
      wethToken: WETH_ADDRESS,
      gasToken: { symbol: 'tTJR', decimals: 18 }
    });
    expect(getInsufficientClaimGasMessage(chain, BigInt(10) ** BigInt(14))).toBe(
      "You have 0.0001 tTJR on tajir-testnet, not enough to pay for this claim's gas"
    );
  });

  it('uses the generic wording on a custom gas token chain without gasToken', () => {
    const chain = makeChain({ name: 'tajir-testnet', wethToken: WETH_ADDRESS });
    expect(getInsufficientClaimGasMessage(chain, BigInt(0))).toBe(
      `You have 0 of ${GENERIC_GAS_TOKEN_LABEL} on tajir-testnet, not enough to pay for this claim's gas`
    );
  });
});

describe('isGasInsufficient', () => {
  it('is false when the balance is unknown (loading or failed read)', () => {
    expect(isGasInsufficient({ nativeBalance: undefined, gasCost: BigInt(100) })).toBe(false);
  });

  it('is true for a zero balance, with or without an estimate', () => {
    expect(isGasInsufficient({ nativeBalance: BigInt(0) })).toBe(true);
    expect(isGasInsufficient({ nativeBalance: BigInt(0), gasCost: BigInt(0) })).toBe(true);
    expect(isGasInsufficient({ nativeBalance: BigInt(0), gasCost: BigInt(100) })).toBe(true);
  });

  it('is true when the balance is below the estimated gas cost', () => {
    expect(isGasInsufficient({ nativeBalance: BigInt(99), gasCost: BigInt(100) })).toBe(true);
  });

  it('is false when the balance covers the estimated gas cost exactly', () => {
    expect(isGasInsufficient({ nativeBalance: BigInt(100), gasCost: BigInt(100) })).toBe(false);
  });

  it('falls back to the zero-balance rule when there is no estimate', () => {
    expect(isGasInsufficient({ nativeBalance: BigInt(1) })).toBe(false);
    expect(isGasInsufficient({ nativeBalance: BigInt(1), gasCost: undefined })).toBe(false);
  });
});

describe('getNativeBridgeAdvisory', () => {
  it("names the destination's gas token when the chain declares gasToken", () => {
    const chain = makeChain({
      name: 'tajir-testnet',
      wethToken: WETH_ADDRESS,
      gasToken: { symbol: 'tTJR', decimals: 18 }
    });
    expect(getNativeBridgeAdvisory(chain)).toEqual({
      title: "You'll receive WETH on tajir-testnet",
      body: "Bridging ETH to tajir-testnet this way mints wrapped ETH (WETH) there. tajir-testnet's native token, used to pay for gas, is tTJR.",
      linkLead: 'To get tTJR, use its'
    });
  });

  it('falls back to the currency symbol when wethToken is not set', () => {
    expect(getNativeBridgeAdvisory(makeChain({ name: 'L2' }))).toEqual({
      title: "You'll receive WETH on L2",
      body: "Bridging ETH to L2 this way mints wrapped ETH (WETH) there. L2's native token, used to pay for gas, is ETH.",
      linkLead: 'To get ETH, use its'
    });
  });

  it('uses the generic wording, and never claims ETH, on a custom gas token chain without gasToken', () => {
    const advisory = getNativeBridgeAdvisory(
      makeChain({ name: 'tajir-testnet', wethToken: WETH_ADDRESS })
    );
    expect(advisory).toEqual({
      title: "You'll receive WETH on tajir-testnet",
      body: "Bridging ETH to tajir-testnet this way mints wrapped ETH (WETH) there, not tajir-testnet's native token, which is used to pay for gas.",
      linkLead: `To get ${GENERIC_GAS_TOKEN_LABEL}, use its`
    });
    expect(`${advisory.body} ${advisory.linkLead}`).not.toMatch(/native ETH|is ETH/);
  });
});

describe('getBridgeGasFailureMessage', () => {
  const tajir = makeChain({
    name: 'tajir-testnet',
    wethToken: WETH_ADDRESS,
    gasToken: { symbol: 'tTJR', decimals: 18 }
  });

  it("is the form's own sentence when the balance is known", () => {
    expect(getBridgeGasFailureMessage(tajir, BigInt(0))).toBe(
      getGasBalanceMessage(tajir, BigInt(0))
    );
    expect(getBridgeGasFailureMessage(tajir, BigInt(0))).toBe(
      'You have 0 tTJR on tajir-testnet to pay for gas'
    );
  });

  it('only names the gas token when the balance could not be read', () => {
    expect(getBridgeGasFailureMessage(tajir, undefined)).toBe(
      "You don't have enough tTJR on tajir-testnet to pay for gas"
    );
    expect(
      getBridgeGasFailureMessage(
        makeChain({ name: 'tajir-testnet', wethToken: WETH_ADDRESS }),
        undefined
      )
    ).toBe(`You don't have enough of ${GENERIC_GAS_TOKEN_LABEL} on tajir-testnet to pay for gas`);
  });
});

describe('getGasBalanceLabel', () => {
  it('names the gas token and formats the balance with its decimals', () => {
    const chain = makeChain({
      wethToken: WETH_ADDRESS,
      gasToken: { symbol: 'tTJR', decimals: 18 }
    });
    expect(getGasBalanceLabel(chain, BigInt(5) * BigInt(10) ** BigInt(18))).toBe(
      'Gas balance: 5 tTJR'
    );
    expect(getGasBalanceLabel(chain, BigInt(0))).toBe('Gas balance: 0 tTJR');
  });

  it('uses a generic label on a custom gas token chain without gasToken', () => {
    expect(
      getGasBalanceLabel(makeChain({ wethToken: WETH_ADDRESS }), BigInt(10) ** BigInt(18))
    ).toBe('Native gas token balance: 1');
  });
});
