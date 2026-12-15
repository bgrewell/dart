// Playwright functions for examples/procedures/browser-script.yaml. DART
// calls an exported function with the browser session's live page, the
// step's inputs, a directory for files to keep and a log; what it returns
// is the step's document, as a run: script's stdout is.

// createDeployment creates a deployment through the new-deployment form,
// on the page the steps before it signed in on. When the name is taken,
// it claims the name-taken outcome, which DART checks in the page.
export async function createDeployment({ page, inputs, artifactDir, log }) {
  log(`creating deployment ${inputs.name}`);
  await page.getByRole('link', { name: 'Create deployment' }).click();
  await page.getByLabel('Name').fill(inputs.name);
  await page.getByRole('button', { name: 'Create' }).click();
  await page.waitForLoadState('load');

  const alert = page.getByRole('alert');
  if (await alert.isVisible()) {
    const message = await alert.innerText();
    log(`the app said: ${message}`);
    return { outcome: 'name-taken', message };
  }

  const row = page.getByTestId('deployment').filter({ has: page.getByRole('cell', { name: inputs.name, exact: true }) });
  const id = (await row.getByRole('cell').first().innerText()).trim();
  const count = await page.getByTestId('deployment').count();
  // A file left in artifactDir is kept in the run record, under files/
  await (await import('node:fs/promises')).writeFile(`${artifactDir}/created.json`, JSON.stringify({ id, name: inputs.name }) + '\n');
  return { id, count };
}
