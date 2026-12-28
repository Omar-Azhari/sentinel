import { describe, expect, it } from 'vitest'
import { duration, fmtFull, fmtTime, pct, relative, tzAbbr } from './format'

describe('time zone rendering', () => {
  it('renders UTC instants in the workspace zone, across DST', () => {
    // 2026-04-04 15:30Z is 02:30 AEDT on 5 April; at 16:30Z clocks went back.
    expect(fmtTime('2026-04-04T15:30:00Z', 'Australia/Sydney', false)).toBe('02:30')
    expect(fmtTime('2026-04-04T16:30:00Z', 'Australia/Sydney', false)).toBe('02:30')
    expect(tzAbbr('Australia/Sydney', new Date('2026-04-04T15:30:00Z'))).toBe('AEDT')
    expect(tzAbbr('Australia/Sydney', new Date('2026-04-04T16:30:00Z'))).toBe('AEST')
  })

  it('labels the zone in full timestamps', () => {
    expect(fmtFull('2026-12-24T22:00:00Z', 'Australia/Perth')).toMatch(/06:00:00 AWST$/)
    expect(fmtFull(null, 'UTC')).toBe('—')
  })

  it('formats relative times without negative values', () => {
    const now = Date.parse('2026-12-25T00:00:00Z')
    expect(relative('2026-12-24T23:59:58Z', now)).toBe('just now')
    expect(relative('2026-12-24T23:58:00Z', now)).toBe('2m ago')
    expect(relative('2026-12-25T00:05:00Z', now)).toBe('in 5m 00s')
  })
})

describe('numbers', () => {
  it('never rounds availability up to 100%', () => {
    expect(pct(99.996)).toBe('99.99%')
    expect(pct(100)).toBe('100.00%')
    expect(pct(null)).toBe('—')
  })

  it('formats durations compactly', () => {
    expect(duration(45)).toBe('45s')
    expect(duration(200)).toBe('3m 20s')
    expect(duration(3840)).toBe('1h 04m')
    expect(duration(2 * 86400 + 3 * 3600)).toBe('2d 3h')
  })
})
