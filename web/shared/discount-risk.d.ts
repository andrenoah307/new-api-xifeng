export interface DiscountRiskPolicy {
  enabled: boolean;
  first_discount_only: boolean;
  ip_limit_enabled: boolean;
  device_limit_enabled: boolean;
  retention_days: number;
  user_attempts_per_minute: number;
  ip_attempts_per_minute: number;
  blocked_user_ids: number[];
  blocked_ips: string[];
}
export const discountRiskDefaults: DiscountRiskPolicy;
export function parseDiscountRisk(raw: string): DiscountRiskPolicy;
