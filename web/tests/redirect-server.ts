import { createServer } from 'node:http'
import type { Fixture } from './fixtures'

export async function redirectServer(fixture: Fixture) {
  const server = createServer((_request, response) => {
    response.writeHead(fixture.status, fixture.headers)
    response.end()
  })
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  const address = server.address()
  if (!address || typeof address === 'string')
    throw new Error('Missing fixture server address.')
  return {
    url: 'http://127.0.0.1:' + address.port + '/decision',
    close: () =>
      new Promise<void>((resolve, reject) => {
        server.close((error) => {
          if (error) reject(error)
          else resolve()
        })
      }),
  }
}
