/**
 * Catalogue browsing for the customer app.
 *
 * <p>The list comes from the server's published offers, the same rule the
 * checkout preview prices against: a product shown here is one the preview will
 * price, and one missing here is one the preview would refuse. The page does
 * not filter or sort on its own — a client-side filter that disagreed with the
 * server's would show a product that cannot be bought.
 */
import { ApiClient, type Product } from '../shared/api'

export async function listSellableProducts(client: ApiClient): Promise<Product[]> {
  const products = await client.listProducts()
  return products ?? []
}

/**
 * Adds one product to the buyer's cart.
 *
 * <p>The quantity is the buyer's intent, not a running total: the server adds
 * it to whatever is there. The operation id is minted per click inside the
 * client, so a retried add converges instead of doubling.
 */
export async function addToCart(client: ApiClient, productId: string, quantity = 1): Promise<void> {
  if (quantity < 1) {
    throw new Error('quantity must be at least 1')
  }
  await client.addToCart(productId, quantity)
}
