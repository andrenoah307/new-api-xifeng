export const discountRiskDefaults = {
  enabled: false,
  first_discount_only: true,
  ip_limit_enabled: true,
  device_limit_enabled: true,
  retention_days: 30,
  user_attempts_per_minute: 10,
  ip_attempts_per_minute: 30,
  blocked_user_ids: [],
  blocked_ips: [],
};

export function parseDiscountRisk(raw) {
  let values;
  try {
    values = JSON.parse(raw || "{}");
  } catch {
    values = {};
  }
  return {
    ...discountRiskDefaults,
    ...values,
    blocked_user_ids: values?.blocked_user_ids ?? [],
    blocked_ips: values?.blocked_ips ?? [],
  };
}
