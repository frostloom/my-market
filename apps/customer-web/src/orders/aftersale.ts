/**
 * After-sale requests.
 *
 * <p>The operation id is the server's command key, so the page mints one per
 * request rather than per render: a retried submission returns the original
 * instead of claiming the units twice. The reason is free text the buyer
 * writes; the server stores it, and the merchant reads it when deciding.
 */
import { ApiClient, type AfterSaleRequest } from '../shared/api'

export async function requestAfterSale(
  client: ApiClient,
  lineId: string,
  quantity: number,
  reason: string,
  operationId: string,
): Promise<AfterSaleRequest> {
  if (quantity < 1) {
    throw new Error('quantity must be at least 1')
  }
  if (!reason.trim()) {
    // The server accepts an empty reason, but a merchant deciding on a refund
    // with no stated reason is deciding on nothing. The page refuses first.
    throw new Error('reason is required')
  }
  return client.requestAfterSale(lineId, quantity, reason, operationId)
}
