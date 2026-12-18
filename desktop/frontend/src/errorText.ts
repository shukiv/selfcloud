export function errorText(error: unknown, fallback: string): string {
  if (error instanceof Error) return error.message.trim() !== "" ? error.message : fallback;
  if (typeof error === "string") return error.trim() !== "" ? error : fallback;
  if (typeof error === "object" && error !== null && "message" in error) {
    const message = error.message;
    if (typeof message === "string" && message.trim() !== "") return message;
  }
  return fallback;
}
