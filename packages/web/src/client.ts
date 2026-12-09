import { request } from './http'

/**
 * A base-URL-bound client. Each app subclasses it with its own wire types; the
 * domain modules reuse {@link HttpClient.get} and {@link HttpClient.post} rather
 * than building a second request layer.
 */
export class HttpClient {
  /**
   * The API's origin.
   *
   * <p>Empty means same origin: in production the API sits behind the same
   * reverse proxy as the page. In development the service is a separate port,
   * so the app is built with the origin it should talk to.
   */
  protected readonly baseUrl: string

  constructor(baseUrl: string = '') {
    this.baseUrl = baseUrl
  }

  async get<T>(path: string): Promise<T> {
    return request<T>(this.baseUrl, path)
  }

  /** A typed write for a domain module. See {@link get}. */
  async post<T = void>(path: string, body?: unknown): Promise<T> {
    const init: RequestInit = { method: 'POST' }
    if (body !== undefined) {
      init.body = JSON.stringify(body)
    }
    return request<T>(this.baseUrl, path, init)
  }
}
