/** Coalesce snapshots per node; invalidations received in flight require a fresh snapshot. */
export class NodeRequestFlights {
  private flights = new Map<string, { dirty: boolean; promise: Promise<void> }>();

  run(node: string, invalidate: boolean, load: () => Promise<void>): Promise<void> {
    const existing = this.flights.get(node);
    if (existing) {
      if (invalidate) existing.dirty = true;
      return existing.promise;
    }
    const flight = { dirty: false, promise: Promise.resolve() };
    flight.promise = Promise.resolve().then(async () => {
      try {
        do {
          flight.dirty = false;
          await load();
        } while (flight.dirty);
      } finally {
        if (this.flights.get(node) === flight) this.flights.delete(node);
      }
    });
    this.flights.set(node, flight);
    return flight.promise;
  }
}
