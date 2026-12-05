import { describe, expect, it } from 'vitest'

import { formatDuration, formatMeanMinutes } from './format'

describe('formatMeanMinutes', () => {
  it.each([
    [0, '0 min'],
    [1, '1 min'],
    [45, '45 min'],
    [59, '59 min'],
  ])('keeps %i minutes as minutes', (input, expected) => {
    expect(formatMeanMinutes(input)).toBe(expected)
  })

  it.each([
    [60, '1h'],
    [61, '1h 01m'],
    [90, '1h 30m'],
    [125, '2h 05m'],
    [135, '2h 15m'],
  ])('converts %i minutes to hours', (input, expected) => {
    expect(formatMeanMinutes(input)).toBe(expected)
  })
})

describe('formatDuration', () => {
  it.each([
    [0, '0h 00m'],
    [45, '0h 45m'],
    [60, '1h'],
    [120, '2h'],
    [150, '2h 30m'],
  ])('formats %i minutes as %s', (input, expected) => {
    expect(formatDuration(input)).toBe(expected)
  })
})
