import assert from 'node:assert/strict';

// Public copy must not contain source endpoints or internal routing notes.
const internal = /上游|供应商|供應商|中转商|中轉商|内部账单|內部帳單|账单型号|帳單型號|模型映射|\bupstream\b|\bsuppliers?\b|\bresellers?\b|\bprovider\s+(?:account|billing|endpoint)\b|https?:\/\/|(?:[a-z0-9][a-z0-9-]*\.)+[a-z]{2,}(?:\b|\/)/i;
export function assertCustomerOffers(offers = []) {
  for (const offer of offers) for (const key of ['group_name', 'note']) {
    assert.ok(!internal.test(offer[key] ?? ''), 'CUSTOMER_DISPLAY_INTERNAL_TEXT:' + key);
  }
}
