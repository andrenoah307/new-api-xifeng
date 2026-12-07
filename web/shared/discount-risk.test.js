import { expect, test } from "bun:test";
import { parseDiscountRisk } from "./discount-risk.js";

test("old settings default off and nullable blacklists remain editable", () => {
  expect(parseDiscountRisk("").enabled).toBe(false);
  expect(parseDiscountRisk('{"enabled":true,"blocked_ips":null,"blocked_user_ids":null}'))
    .toMatchObject({ enabled: true, blocked_ips: [], blocked_user_ids: [] });
  expect(parseDiscountRisk("invalid").enabled).toBe(false);
});
