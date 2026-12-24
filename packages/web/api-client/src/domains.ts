import type { ApiClient, Query } from './http'

export type Json = Record<string, unknown>

export interface MediaView {
  id: string
  url: string
  contentType: string
  sizeBytes: number
}

export interface SocketTicketView {
  ticket: string
  expiresAt: string
}

function uploadMedia(client: ApiClient, file: File | Blob): Promise<MediaView> {
  const form = new FormData()
  const name = typeof File !== 'undefined' && file instanceof File ? file.name : 'upload'
  form.append('file', file, name)
  return client.post('/api/media', form) as Promise<MediaView>
}

export interface ProductVariantView {
  skuId: number
  variantKey?: string
  name: string
  spec: string
  attributes?: Record<string, string>
  priceCents: number
  priceVersion: number
  availableStock?: number
  sortOrder?: number
}

export interface ProductView {
  productId: number
  skuId: number
  shopId: number
  merchantId: number
  shopName: string
  name: string
  spec: string
  category?: string
  aiProduct: boolean
  entitlementKind: string
  entitlementPlanRef: string
  priceCents: number
  priceVersion: number
  availableStock: number
  productVersion: number
  images?: string[]
  attributes?: Record<string, string>
  variants?: ProductVariantView[]
}

export interface ManagedProductView {
  productId: number
  shopId: number
  name: string
  spec: string
  category?: string
  aiProduct: boolean
  entitlementPlanRef?: string
  entitlementKind: string
  priceCents: number
  status: string
  version: number
  priceVersion: number
  images?: string[]
  attributes?: Record<string, string>
  variants?: ProductVariantView[]
}

export interface ProductCategorySummary {
  category: string
  total: number
  published: number
  pendingReview: number
  draft: number
  delisted: number
}

export interface ProductOperationsView {
  categories: ProductCategorySummary[]
  products: ManagedProductView[]
  total: number
}

export interface CartLine {
  lineId: string
  skuId: number
  productId: number
  shopId: number
  quantity: number
  unitPriceCents: number
  productName: string
}

export interface CartView {
  cartId: string
  subjectId: string
  cartVersion: number
  lines: CartLine[]
  shippingCents: number
  payableCents: number
}

export interface PendingAction {
  pending_id?: string
  action_id: string
  task_id?: string
  subagent?: string
  tool: string
  args?: Json
  preview: string
  status: string
  cancel_policy?: string
  confirmation_level?: number
  irreversible?: boolean
  display_name?: string
  running_label?: string
  expires_at?: string
}

export interface ChatResponse {
  session_id: string
  reply: string
  trace?: unknown
  telemetry?: unknown
  pending_confirm: boolean
  pending_preview: string
  pending_tool: string
  pending_action: PendingAction | null
  pending_actions?: PendingAction[]
  tasks?: Json[]
  error?: string
}

export interface CustomerApi {
  me(): Promise<Json>
  meContext(): Promise<Json>
  contentColumns(): Promise<Json[]>
  profile(): Promise<Json>
  saveProfile(body: Json): Promise<Json>
  uploadMedia(file: File | Blob): Promise<MediaView>
  socketTicket(): Promise<SocketTicketView>
  addresses(): Promise<Json[]>
  createAddress(body: Json): Promise<Json>
  updateAddress(addressId: number, body: Json): Promise<Json>
  deleteAddress(addressId: number): Promise<void>
  favorites(): Promise<number[]>
  addFavorite(productId: number): Promise<void>
  removeFavorite(productId: number): Promise<void>
  catalog(query?: { q?: string; shopId?: number; category?: string; kind?: string; sort?: string; limit?: number; offset?: number }): Promise<ProductView[]>
  catalogDetail(productId: number): Promise<ProductView>
  cart(): Promise<CartView>
  addToCart(body: { productId: number; skuId?: number; quantity: number; operationId: string }): Promise<CartView>
  updateCartLine(skuId: number, quantity: number): Promise<CartView>
  removeCartLine(skuId: number): Promise<CartView>
  checkoutPreview(body: { cartVersion: number; couponIds?: number[]; beneficiaryWorkspaceId?: number; addressId?: number }): Promise<Json>
  checkoutConfirm(body: { previewId: number; previewHash: string; operationId: string }): Promise<Json>
  orders(): Promise<Json[]>
  order(orderId: number): Promise<Json>
  orderTracking(orderId: number): Promise<Json>
  cancelOrder(orderId: number): Promise<Json>
  confirmDelivery(orderId: number, lineId: number, operationId: string): Promise<Json>
  beginPayment(checkoutId: number, body: { amountCents: number; quoteVersion: number; operationId: string }): Promise<Json>
  completeMockPayment(tradeId: number): Promise<Json>
  afterSales(): Promise<Json>
  afterSale(requestId: number): Promise<Json>
  applyAfterSale(lineId: number, body: { quantity: number; reason: string; operationId: string; evidenceRefs?: string[] }): Promise<Json>
  shopAfterSales(shopId: number): Promise<Json>
  reports(): Promise<Json[]>
  submitReport(body: { targetType: string; targetId: number; shopId: number; reason: string; contentVersion: number; operationId: string }): Promise<Json>
  reportTimeline(reportId: number): Promise<Json[]>
  appealReport(reportId: number, body: { detail: string }): Promise<Json>
  seckillActivities(): Promise<Json[]>
  buySeckill(activityId: number): Promise<Json>
  seckillReservation(activityId: number): Promise<Json>
  seckillVoucher(voucher: string): Promise<Json>
  coupons(): Promise<Json>
  claimCoupon(templateId: number, operationId: string): Promise<Json>
  myReviews(): Promise<Json>
  shopReviews(shopId: number): Promise<Json>
  createReview(orderId: number, lineId: number, body: { rating: number; text: string; operationId: string; images?: string[] }): Promise<Json>
  deleteReview(reviewId: number, expectedVersion: number): Promise<void>
  conversations(): Promise<Json[]>
  createConversation(body: { contextKind: string; contextRef: number; shopId: number; operationId: string }): Promise<Json>
  openConversation(conversationId: number, expectedVersion: number): Promise<Json>
  messages(conversationId: number, after?: number): Promise<Json[]>
  sendMessage(conversationId: number, body: { clientMessageId: string; body: string; attachmentRefs?: string[] }): Promise<Json>
  closeConversation(conversationId: number): Promise<Json>
  blockConversation(conversationId: number, reason: string): Promise<Json>
  unblockConversation(conversationId: number): Promise<Json>
  markConversationRead(conversationId: number, sequence: number): Promise<void>
  chat(body: { session_id?: string; message: string; stream?: boolean }, workspaceId?: number, signal?: AbortSignal): Promise<ChatResponse>
  action(body: { session_id: string; action_id: string; decision: string; acknowledged_irreversible?: boolean; confirmation_level?: number }, workspaceId?: number): Promise<ChatResponse>
  tasks(sessionId: string, workspaceId?: number): Promise<Json>
  history(query?: Query, workspaceId?: number): Promise<Json>
  messagesHistory(query?: Query, workspaceId?: number): Promise<Json>
  workspaces(): Promise<Json[]>
  workspaceAccess(workspaceId: number): Promise<Json>
  workspaceOverview(workspaceId: number, days?: number): Promise<Json>
  createWorkspace(body: Json): Promise<Json>
  workspaceMembers(workspaceId: number): Promise<Json[]>
  addWorkspaceMember(workspaceId: number, body: Json): Promise<Json>
  updateWorkspaceMember(workspaceId: number, subject: string, body: Json): Promise<Json>
  removeWorkspaceMember(workspaceId: number, subject: string): Promise<Json>
  workspaceKeys(workspaceId: number): Promise<Json[]>
  createWorkspaceKey(workspaceId: number, body: Json): Promise<Json>
  revokeWorkspaceKey(workspaceId: number, keyId: number): Promise<Json>
  setWorkspaceKeyStatus(workspaceId: number, keyId: number, status: number): Promise<Json>
  workspaceUsage(workspaceId: number, query?: Query): Promise<Json>
  redeemWorkspaceVoucher(workspaceId: number, code: string): Promise<Json>
  cancelWorkspaceSubscription(workspaceId: number): Promise<Json>
  models(query?: Query): Promise<Json[]>
  plans(query?: Query): Promise<Json[]>
}

function asList(value: unknown): Json[] {
  if (Array.isArray(value)) return value as Json[]
  if (value && typeof value === 'object') {
    const items = (value as Json).items
    if (Array.isArray(items)) return items as Json[]
  }
  return []
}

export function createCustomerApi(client: ApiClient): CustomerApi {
  const workspacePath = (workspaceId?: number, suffix = '') =>
    workspaceId ? `/api/ai/workspaces/${workspaceId}${suffix}` : `/api/ai/assistant${suffix}`
  return {
    me: () => client.get('/api/ai/me'),
    meContext: () => client.get('/api/me/context'),
    contentColumns: () => client.get('/api/content/columns'),
    profile: () => client.get('/api/me/profile'),
    saveProfile: (body) => client.put('/api/me/profile', body),
    uploadMedia: (file) => uploadMedia(client, file),
    socketTicket: () => client.post('/api/messaging/socket-ticket', {}),
    addresses: () => client.get('/api/me/addresses'),
    createAddress: (body) => client.post('/api/me/addresses', body),
    updateAddress: (addressId, body) => client.put(`/api/me/addresses/${addressId}`, body),
    deleteAddress: (addressId) => client.delete(`/api/me/addresses/${addressId}`),
    favorites: () => client.get('/api/me/favorites'),
    addFavorite: (productId) => client.post(`/api/me/favorites/${productId}`, {}),
    removeFavorite: (productId) => client.delete(`/api/me/favorites/${productId}`),
    catalog: (query) => client.get('/api/catalog/products', { query }),
    catalogDetail: (productId) => client.get(`/api/catalog/products/${productId}`),
    cart: () => client.get('/api/cart'),
    addToCart: (body) => client.post('/api/cart/lines', { productId: body.productId, quantity: body.quantity, operationId: body.operationId }),
    updateCartLine: (skuId, quantity) => client.patch(`/api/cart/lines/${skuId}`, { quantity }),
    removeCartLine: (skuId) => client.delete(`/api/cart/lines/${skuId}`),
    checkoutPreview: (body) => client.post('/api/checkout/preview', body),
    checkoutConfirm: (body) => client.post('/api/checkout/confirm', body),
    orders: () => client.get('/api/orders'),
    order: (orderId) => client.get(`/api/orders/${orderId}`),
    orderTracking: (orderId) => client.get(`/api/orders/${orderId}/tracking`),
    cancelOrder: (orderId) => client.post(`/api/orders/${orderId}/cancel`, {}),
    confirmDelivery: (orderId, lineId, operationId) => client.post(`/api/orders/${orderId}/lines/${lineId}/delivery`, { operationId }),
    beginPayment: (checkoutId, body) => client.post(`/api/payments/checkouts/${checkoutId}/begin`, body),
    completeMockPayment: (tradeId) => client.post(`/api/payments/mock/${tradeId}/complete`, {}),
    afterSales: () => client.get('/api/me/after-sales'),
    afterSale: (requestId) => client.get(`/api/me/after-sales/${requestId}`),
    applyAfterSale: (lineId, body) => client.post(`/api/orders/lines/${lineId}/after-sales`, body),
    shopAfterSales: (shopId) => client.get(`/api/shops/${shopId}/after-sales`),
    reports: () => client.get('/api/reports/me'),
    submitReport: (body) => client.post('/api/reports', body),
    reportTimeline: (reportId) => client.get(`/api/reports/${reportId}/timeline`),
    appealReport: (reportId, body) => client.post(`/api/reports/${reportId}/appeal`, body),
    seckillActivities: () => client.get('/api/seckill/activities').then(asList),
    buySeckill: (activityId) => client.post(`/api/seckill/${activityId}/buy`, {}),
    seckillReservation: (activityId) => client.get(`/api/seckill/${activityId}/reservation`),
    seckillVoucher: (voucher) => client.get(`/api/seckill/orders/${encodeURIComponent(voucher)}`),
    coupons: () => client.get('/api/me/coupons'),
    claimCoupon: (templateId, operationId) => client.post(`/api/me/coupons/${templateId}/claim`, { operationId }),
    myReviews: () => client.get('/api/me/reviews'),
    shopReviews: (shopId) => client.get(`/api/shops/${shopId}/reviews`),
    createReview: (orderId, lineId, body) => client.post(`/api/orders/${orderId}/lines/${lineId}/reviews`, body),
    deleteReview: (reviewId, expectedVersion) => client.request('DELETE', `/api/reviews/${reviewId}`, { body: { expectedVersion } }),
    conversations: () => client.get('/api/conversations'),
    createConversation: (body) => client.post('/api/conversations', body),
    openConversation: (conversationId, expectedVersion) => client.post(`/api/conversations/${conversationId}/open`, { expectedVersion }),
    messages: (conversationId, after = 0) => client.get(`/api/conversations/${conversationId}/messages`, { query: { after } }),
    sendMessage: (conversationId, body) => client.post(`/api/conversations/${conversationId}/messages`, body),
    closeConversation: (conversationId) => client.post(`/api/conversations/${conversationId}/close`, {}),
    blockConversation: (conversationId, reason) => client.post(`/api/conversations/${conversationId}/block`, { reason }),
    unblockConversation: (conversationId) => client.post(`/api/conversations/${conversationId}/unblock`, {}),
    markConversationRead: (conversationId, sequence) => client.post(`/api/conversations/${conversationId}/read`, { sequence }),
    chat: (body, workspaceId, signal) => client.post(workspacePath(workspaceId, '/chat'), body, signal ? { signal } : undefined),
    action: (body, workspaceId) => client.post(workspacePath(workspaceId, '/actions'), body),
    tasks: (sessionId, workspaceId) => client.get(workspacePath(workspaceId, '/tasks'), { query: { session_id: sessionId } }),
    history: (query, workspaceId) => client.get(workspacePath(workspaceId, '/history'), { query }),
    messagesHistory: (query, workspaceId) => client.get(workspacePath(workspaceId, '/messages'), { query }),
    workspaces: () => client.get('/api/ai/workspaces').then(asList),
    workspaceAccess: (workspaceId) => client.get(`/api/ai/workspaces/${workspaceId}/access`),
    workspaceOverview: (workspaceId, days) => client.get(`/api/ai/workspaces/${workspaceId}/overview`, { query: { days } }),
    createWorkspace: (body) => client.post('/api/ai/workspaces', body),
    workspaceMembers: (workspaceId) => client.get(`/api/ai/workspaces/${workspaceId}/members`).then(asList),
    addWorkspaceMember: (workspaceId, body) => client.post(`/api/ai/workspaces/${workspaceId}/members`, body),
    updateWorkspaceMember: (workspaceId, subject, body) => client.patch(`/api/ai/workspaces/${workspaceId}/members/${encodeURIComponent(subject)}`, body),
    removeWorkspaceMember: (workspaceId, subject) => client.delete(`/api/ai/workspaces/${workspaceId}/members/${encodeURIComponent(subject)}`),
    workspaceKeys: (workspaceId) => client.get(`/api/ai/workspaces/${workspaceId}/keys`).then(asList),
    createWorkspaceKey: (workspaceId, body) => client.post(`/api/ai/workspaces/${workspaceId}/keys`, body),
    revokeWorkspaceKey: (workspaceId, keyId) => client.delete(`/api/ai/workspaces/${workspaceId}/keys/${keyId}`),
    setWorkspaceKeyStatus: (workspaceId, keyId, status) => client.post(`/api/ai/workspaces/${workspaceId}/keys/${keyId}/status`, { status }),
    workspaceUsage: (workspaceId, query) => client.get(`/api/ai/workspaces/${workspaceId}/usage`, { query }),
    redeemWorkspaceVoucher: (workspaceId, code) => client.post(`/api/ai/workspaces/${workspaceId}/redeem`, { code }),
    cancelWorkspaceSubscription: (workspaceId) => client.post(`/api/ai/workspaces/${workspaceId}/subscription/cancel`, {}),
    models: (query) => client.get('/api/ai/models', { query }).then(asList),
    plans: (query) => client.get('/api/ai/plans', { query }).then(asList),
  }
}

export interface OperationsApi {
  createMerchantApplication(body: Json): Promise<Json>
  onBehalfMerchantApplication(body: Json): Promise<Json>
  merchantApplications(query?: Query): Promise<Json[]>
  myMerchantApplications(): Promise<Json[]>
  approveMerchantApplication(applicationId: number, body?: Json): Promise<Json>
  rejectMerchantApplication(applicationId: number, body?: Json): Promise<Json>
  myShops(): Promise<Json[]>
  shopMembers(shopId: number): Promise<Json[]>
  addShopMember(shopId: number, body: Json): Promise<Json>
  removeShopMember(shopId: number, subjectId: string): Promise<Json>
  products(shopId: number): Promise<Json[]>
  productOperations(query?: { category?: string; status?: string; q?: string }): Promise<ProductOperationsView>
  pendingProducts(): Promise<Json[]>
  createProduct(body: Json): Promise<Json>
  addProductVariant(productId: number, body: Json): Promise<Json>
  updateProduct(productId: number, body: Json): Promise<Json>
  submitProduct(productId: number, expectedVersion: number): Promise<Json>
  reviewProduct(productId: number, body: { decision: string; expectedVersion: number }): Promise<Json>
  publishPrice(body: { skuId: number; priceCents: number; expectedVersion: number }): Promise<Json>
  shopOverview(shopId: number): Promise<Json>
  shopOrders(shopId: number): Promise<Json[]>
  shopOrder(shopId: number, orderId: number): Promise<Json>
  shipLine(shopId: number, orderId: number, lineId: number, body: { trackingRef: string; expectedVersion: number }): Promise<Json>
  shopInventory(shopId: number): Promise<Json[]>
  stockIn(shopId: number, skuId: number, body: { quantity: number; reason: string; idemKey: string }): Promise<Json>
  inventoryMovements(shopId: number, skuId: number, limit?: number): Promise<Json[]>
  shopAfterSales(shopId: number): Promise<Json>
  decideAfterSale(requestId: number, body: Json): Promise<Json>
  shopReviews(shopId: number): Promise<Json>
  shopReviewQueue(shopId: number): Promise<Json>
  replyReview(reviewId: number, body: Json): Promise<Json>
  reviewQueue(): Promise<Json>
  moderateReview(reviewId: number, body: Json): Promise<Json>
  reportQueue(): Promise<Json>
  claimReport(reportId: number): Promise<Json>
  actReport(reportId: number, body: Json): Promise<Json>
  rejectReport(reportId: number, body: Json): Promise<Json>
  closeReport(reportId: number): Promise<Json>
  reportTimeline(reportId: number): Promise<Json>
  reportEvidence(reportId: number): Promise<Json>
  afterSaleQueue(): Promise<Json>
  refundAfterSale(requestId: number, generation: number): Promise<Json>
  fulfillmentQueue(): Promise<Json>
  fulfillmentTask(taskId: number): Promise<Json>
  retryFulfillment(taskId: number, expectedVersion: number): Promise<Json>
  seckillCampaigns(): Promise<Json[]>
  seckillReservations(allocationId: number): Promise<Json[]>
  seckillPoison(): Promise<Json[]>
  closeSeckillCampaign(allocationId: number, activityId: number): Promise<Json>
  seckillAdminActivities(query?: Query): Promise<Json[]>
  createSeckillActivity(body: Json): Promise<Json>
  uploadMedia(file: File | Blob): Promise<MediaView>
  socketTicket(): Promise<SocketTicketView>
  analyticsMetric(metric: string, query?: Query): Promise<Json>
  analyticsCatalog(): Promise<Json>
  couponTemplates(): Promise<Json[]>
  createCouponTemplate(body: Json): Promise<Json>
  changeCouponTemplateStatus(templateId: number, status: string): Promise<Json>
  couponInstances(query?: Query): Promise<Json[]>
  couponLedger(couponId: number): Promise<Json[]>
  contentAdminColumns(): Promise<Json[]>
  createContentColumn(body: Json): Promise<Json>
  updateContentColumn(columnId: number, body: Json): Promise<Json>
  changeContentColumnStatus(columnId: number, body: Json): Promise<Json>
  assignContentProduct(columnId: number, body: Json): Promise<Json>
  removeContentProduct(columnId: number, productId: number): Promise<Json>
  adminGet<T = Json>(path: string, query?: Query): Promise<T>
  adminPost<T = Json>(path: string, body?: unknown): Promise<T>
  adminDelete<T = Json>(path: string, query?: Query): Promise<T>
  adminChat(body: { message: string; session_id?: string; tenant_id?: number; stream?: boolean }): Promise<ChatResponse>
}

export function createOperationsApi(client: ApiClient): OperationsApi {
  return {
    createMerchantApplication: (body) => client.post('/api/merchants/applications', body),
    onBehalfMerchantApplication: (body) => client.post('/api/merchants/applications/on-behalf', body),
    merchantApplications: (query) => client.get('/api/merchants/applications', { query }),
    myMerchantApplications: () => client.get('/api/merchants/applications/mine'),
    approveMerchantApplication: (applicationId, body) => client.post(`/api/merchants/applications/${applicationId}/approve`, body ?? {}),
    rejectMerchantApplication: (applicationId, body) => client.post(`/api/merchants/applications/${applicationId}/reject`, body ?? {}),
    myShops: () => client.get('/api/me/shops'),
    shopMembers: (shopId) => client.get(`/api/shops/${shopId}/members`),
    addShopMember: (shopId, body) => client.post(`/api/shops/${shopId}/members`, body),
    removeShopMember: (shopId, subjectId) => client.delete(`/api/shops/${shopId}/members/${encodeURIComponent(subjectId)}`),
    products: (shopId) => client.get('/api/products', { query: { shopId } }),
    productOperations: (query) => client.get('/api/products/operations', { query }),
    pendingProducts: () => client.get('/api/products/review-queue'),
    createProduct: (body) => client.post('/api/products', body),
    addProductVariant: (productId, body) => client.post(`/api/products/${productId}/variants`, body),
    updateProduct: (productId, body) => client.put(`/api/products/${productId}`, body),
    submitProduct: (productId, expectedVersion) => client.post(`/api/products/${productId}/submit`, { expectedVersion }),
    reviewProduct: (productId, body) => client.post(`/api/products/${productId}/review`, body),
    publishPrice: (body) => client.post('/api/products/prices', body),
    shopOverview: (shopId) => client.get(`/api/shops/${shopId}/overview`),
    shopOrders: (shopId) => client.get(`/api/shops/${shopId}/orders`),
    shopOrder: (shopId, orderId) => client.get(`/api/shops/${shopId}/orders/${orderId}`),
    shipLine: (shopId, orderId, lineId, body) => client.post(`/api/shops/${shopId}/orders/${orderId}/lines/${lineId}/ship`, body),
    shopInventory: (shopId) => client.get(`/api/shops/${shopId}/inventory`),
    stockIn: (shopId, skuId, body) => client.post(`/api/shops/${shopId}/inventory/${skuId}/stock-in`, body),
    inventoryMovements: (shopId, skuId, limit = 100) => client.get(`/api/shops/${shopId}/inventory/${skuId}/movements`, { query: { limit } }),
    shopAfterSales: (shopId) => client.get(`/api/shops/${shopId}/after-sales`),
    decideAfterSale: (requestId, body) => client.post(`/api/after-sales/${requestId}/decision`, body),
    shopReviews: (shopId) => client.get(`/api/shops/${shopId}/reviews`),
    shopReviewQueue: (shopId) => client.get(`/api/shops/${shopId}/reviews/queue`),
    replyReview: (reviewId, body) => client.post(`/api/reviews/${reviewId}/reply`, body),
    reviewQueue: () => client.get('/api/reviews/queue'),
    moderateReview: (reviewId, body) => client.post(`/api/reviews/${reviewId}/moderation`, body),
    reportQueue: () => client.get('/api/reports/queue'),
    claimReport: (reportId) => client.post(`/api/reports/${reportId}/claim`, {}),
    actReport: (reportId, body) => client.post(`/api/reports/${reportId}/action`, body),
    rejectReport: (reportId, body) => client.post(`/api/reports/${reportId}/reject`, body),
    closeReport: (reportId) => client.post(`/api/reports/${reportId}/close`, {}),
    reportTimeline: (reportId) => client.get(`/api/reports/${reportId}/timeline`),
    reportEvidence: (reportId) => client.get(`/api/reports/${reportId}/evidence`),
    afterSaleQueue: () => client.get('/api/after-sales/queue'),
    refundAfterSale: (requestId, generation) => client.post(`/api/after-sales/${requestId}/refund`, { generation }),
    fulfillmentQueue: () => client.get('/api/fulfillment/queue'),
    fulfillmentTask: (taskId) => client.get(`/api/fulfillment/${taskId}`),
    retryFulfillment: (taskId, expectedVersion) => client.post(`/api/fulfillment/${taskId}/retry`, { expectedVersion }),
    seckillCampaigns: () => client.get('/api/seckill/campaigns'),
    seckillReservations: (allocationId) => client.get(`/api/seckill/campaigns/${allocationId}/reservations`),
    seckillPoison: () => client.get('/api/seckill/poison'),
    closeSeckillCampaign: (allocationId, activityId) => client.post(`/api/seckill/campaigns/${allocationId}/close`, { activityId }),
    seckillAdminActivities: (query) => client.get('/api/seckill/admin/activities', { query }).then(asList),
    createSeckillActivity: (body) => client.post('/api/seckill/admin/activities', body),
    uploadMedia: (file) => uploadMedia(client, file),
    socketTicket: () => client.post('/api/messaging/socket-ticket', {}),
    analyticsMetric: (metric, query) => client.get(`/api/analytics/metrics/${encodeURIComponent(metric)}`, { query }),
    analyticsCatalog: () => client.get('/api/analytics/catalog'),
    couponTemplates: () => client.get('/api/coupons/templates'),
    createCouponTemplate: (body) => client.post('/api/coupons/templates', body),
    changeCouponTemplateStatus: (templateId, status) => client.post(`/api/coupons/templates/${templateId}/status`, { status }),
    couponInstances: (query) => client.get('/api/coupons/instances', { query }),
    couponLedger: (couponId) => client.get(`/api/coupons/instances/${couponId}/ledger`),
    contentAdminColumns: () => client.get('/api/content/admin/columns'),
    createContentColumn: (body) => client.post('/api/content/admin/columns', body),
    updateContentColumn: (columnId, body) => client.put(`/api/content/admin/columns/${columnId}`, body),
    changeContentColumnStatus: (columnId, body) => client.post(`/api/content/admin/columns/${columnId}/status`, body),
    assignContentProduct: (columnId, body) => client.post(`/api/content/admin/columns/${columnId}/products`, body),
    removeContentProduct: (columnId, productId) => client.delete(`/api/content/admin/columns/${columnId}/products/${productId}`),
    adminGet: (path, query) => client.get(`/api/ai/admin${path}`, { query }),
    adminPost: (path, body) => client.post(`/api/ai/admin${path}`, body ?? {}),
    adminDelete: (path, query) => client.delete(`/api/ai/admin${path}`, { query }),
    adminChat: (body) => client.post('/api/ai/admin/chat', body),
  }
}
