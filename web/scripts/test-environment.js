// Deployment values must not redirect fixtures to an operator's installation.
// Keep coverage, database fixture and other internal test controls intact.
export function isolateDeploymentEnvironment(environment, settingNames) {
  const deploymentNames = new Set([...settingNames, 'PIPED_ENV_FILE']);
  return Object.fromEntries(
    Object.entries(environment).filter(([name]) => !deploymentNames.has(name)),
  );
}
