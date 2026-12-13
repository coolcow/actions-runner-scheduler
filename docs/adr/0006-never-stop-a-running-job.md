# Running jobs are never stopped

Planning, overrides, shutdown, restart and updates leave busy runners alone. A restarted scheduler adopts them and counts them against the budget until they finish. Priority therefore only decides which job starts next: an urgent job waits for room and never preempts a running one. Stopping a job half-way loses its work and can leave deployments or releases half done, and that costs more than the wait.
