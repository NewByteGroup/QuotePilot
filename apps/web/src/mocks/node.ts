import { setupServer } from 'msw/node'

import { authHandlers } from './auth-handlers'
import { selectContractHandlers } from './handlers'

export const server = setupServer(...authHandlers, ...selectContractHandlers(true))
