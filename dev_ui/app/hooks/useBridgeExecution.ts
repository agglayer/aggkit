'use client';

import type { BridgeErrorCode, BridgeExecutionState, BridgeFailedStep } from '@/app/types/bridge';
import type { Token } from '@/app/types/token';
import type { Hex } from 'viem';

import { useAggNative } from '@/app/context/aggLayerSdk';
import { useAppMode } from '@/app/context/appMode';
import { usePendingBridges } from '@/app/context/pendingBridges';
import { useWallet } from '@/app/context/walletContext';
import { useSenderAccount } from '@/app/hooks/useSenderAccount';
import { ZERO_ADDRESS } from '@/app/types/bridge';
import { isValidEthereumAddress } from '@/app/utils/address';
import { getNetworkId } from '@/app/utils/chains';
import { normalize } from '@/app/utils/format';
import { BRIDGE_GAS_BUFFER, mapTransactionRequest } from '@/app/utils/transaction';
import {
  getRawErrorText,
  isInsufficientFundsError,
  isRevertError,
  isUserRejectionError
} from '@/app/utils/walletErrors';
import { useCallback, useState } from 'react';
import { usePublicClient, useSendTransaction } from 'wagmi';

export const useBridgeExecution = (params: { fromChainId: number }) => {
  const { fromChainId } = params;
  const native = useAggNative();
  const { chains } = useAppMode();
  const fromChain = chains.find((chain) => chain.id === fromChainId);
  // The bridge send always targets fromChainId's own (possibly overridden)
  // bridge contract, not the mode-level default -- see app/config.ts's
  // buildModeConfig for how each chain's bridgeAddress is resolved.
  const bridgeAddress = fromChain?.bridgeAddress;
  // config.json's chains.<key>.currency.wethToken, resolved. On a network
  // whose native/gas token isn't ether but a custom gasToken, the AggLayer
  // bridge contract deploys a wrapped-ETH contract at this address (its own
  // `WETHToken` state variable) to represent mainnet ETH bridged in — see
  // AgglayerBridge.sol (agglayer/agglayer-contracts v12.2.3): "WETH address
  // will only be present when the native token is not ether, but another
  // gasToken." Bridging that OUT is `bridgeAsset(token: WETHToken, ...)`,
  // which the contract special-cases into a privileged burn
  // (`_bridgeWrappedAsset` -> `tokenWrapped.burn(msg.sender, amount)`, no
  // ERC20 allowance needed) and REQUIRES msg.value to be 0 (reverts with
  // MsgValueNotZero() otherwise) -- unlike the token === address(0) branch,
  // which requires msg.value to equal amount. Passing this as `token` below
  // is enough: native.bridge(...).buildBridgeAsset derives whether to attach
  // value purely from `token === ZERO_ADDRESS`, so a non-zero token here
  // already omits value on its own, matching the contract's requirement.
  const wethToken =
    fromChain?.nativeCurrency.wethToken &&
    normalize(fromChain.nativeCurrency.wethToken) !== normalize(ZERO_ADDRESS)
      ? fromChain.nativeCurrency.wethToken
      : undefined;
  const { address } = useWallet();
  const senderAccount = useSenderAccount();
  const publicClient = usePublicClient({ chainId: fromChainId });
  const { sendTransactionAsync } = useSendTransaction();
  const { addPendingBridge, removePendingBridge } = usePendingBridges();

  const [state, setState] = useState<BridgeExecutionState>({
    isExecuting: false,
    currentStep: 'idle'
  });

  const execute = useCallback(
    async (args: {
      toChainId: number;
      token: Token;
      amountWei: bigint;
      destinationAddress?: string;
      needsApproval: boolean;
      isNative: boolean;
    }) => {
      const walletAddress = isValidEthereumAddress(address) ? address : undefined;

      if (!publicClient || !walletAddress || !senderAccount) {
        setState({
          isExecuting: false,
          currentStep: 'error',
          error: { message: 'Wallet not ready' }
        });
        return;
      }

      setState({ isExecuting: true, currentStep: args.needsApproval ? 'approving' : 'bridging' });

      let localApprovalHash: Hex | undefined;
      let localBridgeHash: Hex | undefined;
      // Which transaction of the flow is being attempted, so a failure can
      // say where it happened.
      let failedStep: BridgeFailedStep = args.needsApproval ? 'approving' : 'bridging';

      try {
        if (!bridgeAddress || !isValidEthereumAddress(bridgeAddress)) {
          throw new Error('Missing bridge address');
        }

        const recipient =
          args.destinationAddress && isValidEthereumAddress(args.destinationAddress)
            ? args.destinationAddress
            : walletAddress;

        const destNetworkId = getNetworkId(chains, args.toChainId);

        const tokenAddress = isValidEthereumAddress(args.token.address)
          ? args.token.address
          : undefined;
        if (!args.isNative && !tokenAddress) {
          throw new Error('Invalid token address');
        }
        const tokenAddressValue = tokenAddress ?? ZERO_ADDRESS;

        // Approval step (ERC20 only)
        if (args.needsApproval && !args.isNative) {
          const erc20 = native.erc20(tokenAddressValue, fromChainId);
          const approveTx = await erc20.buildApprove(
            bridgeAddress,
            args.amountWei.toString(),
            walletAddress
          );

          localApprovalHash = await sendTransactionAsync({
            ...mapTransactionRequest(approveTx),
            account: senderAccount,
            chainId: fromChainId
          });
          setState((prev) => ({ ...prev, approvalTxHash: localApprovalHash }));

          const approvalReceipt = await publicClient.waitForTransactionReceipt({
            hash: localApprovalHash
          });

          if (approvalReceipt.status === 'reverted') {
            // Same reason as the catch below: the modal deliberately shows a
            // generic message, so the only way a reverted approval is
            // diagnosable is this log. Without it the user -- and anyone
            // reading their bug report -- gets "Transaction failed" and
            // nothing else.
            console.error('[bridge-execution] approval transaction reverted', {
              txHash: localApprovalHash,
              blockNumber: approvalReceipt.blockNumber,
              gasUsed: approvalReceipt.gasUsed
            });
            setState({
              isExecuting: false,
              currentStep: 'error',
              approvalTxHash: localApprovalHash,
              error: {
                message: 'Approval transaction reverted',
                txHash: localApprovalHash,
                code: 'REVERTED',
                step: 'approving'
              }
            });
            return;
          }

          setState((prev) => ({ ...prev, currentStep: 'bridging' }));
        }
        failedStep = 'bridging';

        // Bridge step
        const bridgeTx = args.isNative
          ? await native.bridge(bridgeAddress, fromChainId).buildBridgeAsset(
              {
                destinationNetwork: destNetworkId,
                destinationAddress: recipient,
                amount: args.amountWei.toString(),
                token: wethToken ?? ZERO_ADDRESS,
                forceUpdateGlobalExitRoot: true
              },
              walletAddress
            )
          : await native
              .erc20(tokenAddressValue, fromChainId)
              .bridgeTo(destNetworkId, recipient, args.amountWei.toString(), walletAddress, {
                forceUpdateGlobalExitRoot: true
              });

        // BRIDGE_GAS_BUFFER, not a bare estimate: this send passes
        // `forceUpdateGlobalExitRoot: true` above, so it races the global exit
        // root and the SDK's bufferless estimate can leave the inner
        // GlobalExitRootV2 call out of gas -- surfacing as the plain
        // "Bridge transaction reverted" below. See BRIDGE_GAS_BUFFER's comment
        // for the measurement (4.5% of L1 bridges, on an idle system).
        localBridgeHash = await sendTransactionAsync({
          ...mapTransactionRequest(bridgeTx, { gasBuffer: BRIDGE_GAS_BUFFER }),
          account: senderAccount,
          chainId: fromChainId
        });
        setState((prev) => ({ ...prev, bridgeTxHash: localBridgeHash }));

        // Add a local placeholder row to /transactions the instant the wallet
        // returns the tx hash, so the bridge shows up there before aggkit's
        // activity endpoint indexes it -- and before its receipt: the user
        // may open Transactions, or close this flow's modal, while the tx is
        // still being mined. Done here rather than from BridgeCard so it
        // doesn't depend on that component staying mounted;
        // PendingBridgesProvider lives at the app root and persists it.
        // useTransactions.ts drops the placeholder as soon as the real
        // activity feed reports the same transactionHash.
        if (fromChain) {
          const nowSeconds = Math.floor(Date.now() / 1000);
          addPendingBridge({
            hubUID: `pending-${localBridgeHash}`,
            txSender: walletAddress,
            fromAddress: walletAddress,
            receiverAddress: recipient,
            sourceNetwork: fromChain.networkId,
            destinationNetwork: destNetworkId,
            amount: args.amountWei.toString(),
            status: 'PENDING',
            lastUpdatedAt: nowSeconds,
            bridgeHash: `pending-${localBridgeHash}`,
            metadata: '0x',
            leafType: 'asset',
            depositCount: 0,
            transactionIndex: 0,
            transactionHash: localBridgeHash,
            blockNumber: 0,
            // Best-effort: the token's true origin network (what the real
            // activity row will report as originTokenNetwork) can differ from
            // fromChain when bridging an already-wrapped token onward -- the
            // app has no origin tracking for a selected Token beyond
            // "configured on fromChain", so this approximates it as fromChain
            // itself. Wrong only in that multi-hop case, and only until the
            // real row replaces this placeholder.
            originTokenAddress: args.isNative ? ZERO_ADDRESS : args.token.address,
            originTokenNetwork: fromChain.networkId,
            timestamp: nowSeconds,
            leafIndex: 0,
            isPlaceholder: true
          });
        }

        const receipt = await publicClient.waitForTransactionReceipt({ hash: localBridgeHash });

        if (receipt.status === 'reverted') {
          // This branch is the single most common real browser failure, and
          // until 2026-09-17 it was the only error path here that logged
          // NOTHING (unlike the catch below), so it reached users as a bare
          // "Transaction failed" with nothing actionable -- see
          // loadtest/CAPACITY-REPORT.md §5.4.
          //
          // Read `gasUsed` with care: a revert is NOT necessarily what it
          // looks like. §5.3's out-of-gas inner `updateGlobalExitRoot`
          // surfaces here as a plain revert with `gasUsed` at only ~97% of the
          // limit, because EIP-150's 63/64 rule leaves the outer frame enough
          // gas to return -- so `gasUsed` vs the limit does not identify it
          // and only a `callTracer` trace of `txHash` will. The hash is
          // logged precisely so that trace is possible after the fact.
          // The bridge never happened: the placeholder added above would
          // otherwise sit in /transactions as "pending" until it expires.
          removePendingBridge(localBridgeHash);
          console.error('[bridge-execution] bridge transaction reverted', {
            txHash: localBridgeHash,
            blockNumber: receipt.blockNumber,
            gasUsed: receipt.gasUsed
          });
          setState({
            isExecuting: false,
            currentStep: 'error',
            approvalTxHash: localApprovalHash,
            bridgeTxHash: localBridgeHash,
            error: {
              message: 'Bridge transaction reverted',
              txHash: localBridgeHash,
              code: 'REVERTED',
              step: 'bridging'
            }
          });
          return;
        }

        setState({
          isExecuting: false,
          currentStep: 'success',
          approvalTxHash: localApprovalHash,
          bridgeTxHash: localBridgeHash
        });
      } catch (error) {
        // The modal deliberately shows a generic message (see
        // formatErrorMessage) — log the real error so failures are diagnosable.
        console.error('[bridge-execution]', error);
        const message = error instanceof Error ? error.message : 'Transaction failed';

        // Classify the cause, so the modal can name it instead of showing
        // only generic copy (the raw text goes to its "Technical details"):
        //  - a rejected wallet prompt -- nothing else is looked at;
        //  - gas: the error itself (viem's InsufficientFundsError, or a
        //    node's known wording -- see isInsufficientFundsError), or the
        //    wallet's real native balance on the source chain, re-read now,
        //    being 0: it could not have paid for anything, whatever an opaque
        //    wallet/node message said. On a custom gas token chain this is
        //    NOT the balance the form displays (that is WETH). A failed
        //    re-read leaves the balance undefined and changes nothing;
        //  - a revert of the transaction's simulation;
        //  - anything else: no code.
        let code: BridgeErrorCode | undefined;
        let nativeGasBalance: bigint | undefined;
        if (isUserRejectionError(error)) {
          code = 'USER_REJECTED';
        } else {
          try {
            nativeGasBalance = BigInt(await native.getNativeBalance(walletAddress, fromChainId));
          } catch {
            nativeGasBalance = undefined;
          }
          if (isInsufficientFundsError(error) || nativeGasBalance === BigInt(0)) {
            code = 'INSUFFICIENT_GAS';
          } else if (isRevertError(error)) {
            code = 'REVERTED';
          }
        }

        setState({
          isExecuting: false,
          currentStep: 'error',
          approvalTxHash: localApprovalHash,
          bridgeTxHash: localBridgeHash,
          error: {
            message,
            txHash: localBridgeHash ?? localApprovalHash,
            step: failedStep,
            details: getRawErrorText(error),
            ...(code ? { code } : {}),
            ...(nativeGasBalance !== undefined ? { nativeGasBalance } : {})
          }
        });
      }
    },
    [
      addPendingBridge,
      removePendingBridge,
      fromChain,
      address,
      bridgeAddress,
      chains,
      fromChainId,
      native,
      publicClient,
      sendTransactionAsync,
      senderAccount,
      wethToken
    ]
  );

  const reset = useCallback(() => {
    setState({ isExecuting: false, currentStep: 'idle' });
  }, []);

  return { state, execute, reset };
};
