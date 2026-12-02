import { protectedJSON } from "./api";
import { controlPath } from "./controlPlane";

/** 服务端对「能否接管」的回答；与 transfer create 使用同一套资格校验。 */
export type TakeoverReason =
  | "self"
  | "controller"
  | "no_instance"
  | "unknown_role"
  | "not_registered";

export interface NodeTakeoverEligibility {
  id: string;
  self: boolean;
  canTakeOver: boolean;
  reason?: TakeoverReason;
}

export function fetchTakeoverEligibility(): Promise<NodeTakeoverEligibility[]> {
  return protectedJSON<NodeTakeoverEligibility[]>(controlPath("/api/nodes/takeover-eligibility"));
}