type EventHandler = (event: { data: unknown }) => void;

export const Events = {
  On: (_name: string, _handler: EventHandler): (() => void) => () => undefined,
};

export const Call = { ByID: async () => undefined };
export type CancellablePromise<T> = Promise<T>;
