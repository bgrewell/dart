// Reads the deployments page's table into JSON, for a playwright: step:
// {"rows": [{"id", "name", "created_at"}, ...], "count": N, "row": {...}},
// top to bottom, or no rows when the page says there are none yet; "row"
// is the row named inputs.name, or null. The YAML then asserts on the
// whole table at once, and compares it with the API's list.
export async function readDeployments({ page, inputs, log }) {
  const rows = [];
  for (const row of await page.getByTestId('deployment').all()) {
    const cells = row.getByRole('cell');
    rows.push({
      id: (await cells.nth(0).innerText()).trim(),
      name: (await cells.nth(1).innerText()).trim(),
      created_at: await cells.nth(2).locator('time').getAttribute('datetime'),
    });
  }
  log(`the table has ${rows.length} deployment(s)`);
  const row = rows.find((r) => r.name === inputs.name) ?? null;
  return { rows, count: rows.length, row };
}
