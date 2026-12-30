// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Compile-time exhaustiveness guard for discriminated unions and switch statements.
 */
export function assertNever(value: never, context?: string): never {
  const suffix = context ? ` (${context})` : '';
  throw new Error(`Unexpected value${suffix}: ${JSON.stringify(value)}`);
}
