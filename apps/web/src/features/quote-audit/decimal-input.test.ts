import { describe, expect, it } from 'vitest'

import { isSameDecimalAmount, parseDecimalInput } from './decimal-input'

describe('parseDecimalInput', () => {
  it('accepts non-negative integers and dot/comma decimals up to 2 fractional digits', () => {
    expect(parseDecimalInput('0')).toEqual({ ok: true, canonical: '0.00', minorUnits: 0n })
    expect(parseDecimalInput('1150')).toEqual({
      ok: true,
      canonical: '1150.00',
      minorUnits: 115000n,
    })
    expect(parseDecimalInput('1250,5')).toEqual({
      ok: true,
      canonical: '1250.50',
      minorUnits: 125050n,
    })
    expect(parseDecimalInput('1250.50')).toEqual({
      ok: true,
      canonical: '1250.50',
      minorUnits: 125050n,
    })
    expect(parseDecimalInput('  0042,09  ')).toEqual({
      ok: true,
      canonical: '42.09',
      minorUnits: 4209n,
    })
  })

  it('accepts the numeric(14,2) 12-integer-digit ceiling without float precision loss', () => {
    expect(parseDecimalInput('999999999999.99')).toEqual({
      ok: true,
      canonical: '999999999999.99',
      minorUnits: 99999999999999n,
    })
  })

  it.each([
    '',
    '   ',
    '-10',
    '-0.01',
    'abc',
    '12a',
    '1e3',
    '1.5E2',
    '10.123',
    '10,005',
    '1.250,50',
    '1.250.00',
    '1250.',
    '.50',
    ',50',
    '1000000000000',
    '9999999999999.99',
  ])('rejects invalid input %j', (raw) => {
    const result = parseDecimalInput(raw)
    expect(result.ok).toBe(false)
    if ('error' in result) {
      expect(result.error.length).toBeGreaterThan(0)
    }
  })
})

describe('isSameDecimalAmount', () => {
  it('compares numerically via BigInt minor units', () => {
    expect(isSameDecimalAmount('1150', '1150.00')).toBe(true)
    expect(isSameDecimalAmount('1150,0', '1150.00')).toBe(true)
    expect(isSameDecimalAmount('0', '0,00')).toBe(true)
    expect(isSameDecimalAmount('999999999999.99', '999999999999,99')).toBe(true)
    expect(isSameDecimalAmount('1150.00', '1150.01')).toBe(false)
    expect(isSameDecimalAmount('abc', '1150.00')).toBe(false)
  })
})
