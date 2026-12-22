// Inbound message shape normalized from the IM SDK listener.
export interface InboundIMMessage {
  objectName: string;
  fromUserId: string;
  toUserId: string;
  targetId: string;
  conversationType: number;
  content: string;
  messageUId?: string;
}

export type ReadReceiptPlan =
  | { channel: "private"; targetId: string; messageUId: string; sentTime: number }
  | { channel: "group"; conversationType: 3; targetId: string; messageUId: string };

export interface ReadReceiptCandidate {
  messageUId?: string;
  needReceipt?: boolean;
  messageDirection?: number;
  senderUserId?: string;
  targetId?: string;
  conversationType?: number;
  sentTime?: number;
}

export function planReadReceipt(
  msg: ReadReceiptCandidate,
  selfUserId?: string,
): ReadReceiptPlan | null {
  if (!msg.messageUId || msg.needReceipt !== true) return null;
  if (msg.messageDirection === 1) return null;
  if (selfUserId && msg.senderUserId === selfUserId) return null;
  if (!msg.senderUserId || !msg.targetId) return null;
  if (msg.conversationType === 1) {
    return {
      channel: "private",
      targetId: msg.senderUserId,
      messageUId: msg.messageUId,
      sentTime: Number(msg.sentTime || 0),
    };
  }
  if (msg.conversationType === 3) {
    return {
      channel: "group",
      conversationType: 3,
      targetId: msg.targetId,
      messageUId: msg.messageUId,
    };
  }
  return null;
}
