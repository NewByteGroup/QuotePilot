const MAX_INTEGER_DIGITS = 12
const MAX_FRACTION_DIGITS = 2
const DECIMAL_SHAPE = /^\d+(?:[.,]\d+)?$/

export type ParsedDecimalInput =
  { ok: true; canonical: string; minorUnits: bigint } | { ok: false; error: string }

function fail(error: string): ParsedDecimalInput {
  return { ok: false, error }
}

/**
 * Parses a user-entered monetary amount into canonical dot-separated decimal
 * text and integer minor units using BigInt only (never float/Number).
 *
 * Example: parseDecimalInput('1250,5') -> { ok: true, canonical: '1250.50', minorUnits: 125050n }
 */
export function parseDecimalInput(raw: string): ParsedDecimalInput {
  const trimmed = raw.trim()
  if (trimmed.length === 0) return fail('Informe um valor.')
  if (trimmed.startsWith('-')) return fail('O valor não pode ser negativo.')
  if (!DECIMAL_SHAPE.test(trimmed)) {
    return fail('Use apenas números com ponto ou vírgula (ex.: 1250,50).')
  }

  const [intRaw, fracRaw = ''] = trimmed.split(/[.,]/)
  if (fracRaw.length > MAX_FRACTION_DIGITS) {
    return fail('Informe no máximo 2 casas decimais.')
  }

  const intPart = intRaw.replace(/^0+(?=\d)/, '')
  if (intPart.length > MAX_INTEGER_DIGITS) {
    return fail('Valor acima do limite máximo permitido.')
  }

  const paddedFrac = fracRaw.padEnd(MAX_FRACTION_DIGITS, '0')
  const minorUnits = BigInt(intPart) * 100n + BigInt(paddedFrac)
  return { ok: true, canonical: `${intPart}.${paddedFrac}`, minorUnits }
}

/**
 * Compares two decimal inputs numerically in BigInt minor units so "1150"
 * equals "1150.00" without floating-point rounding.
 */
export function isSameDecimalAmount(a: string, b: string): boolean {
  const parsedA = parseDecimalInput(a)
  const parsedB = parseDecimalInput(b)
  if (!parsedA.ok || !parsedB.ok) return false
  return parsedA.minorUnits === parsedB.minorUnits
}
