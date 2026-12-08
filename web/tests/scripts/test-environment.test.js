import { expect, test } from 'vitest';
import { isolateDeploymentEnvironment } from '../../scripts/test-environment.js';

test('deployment settings cannot redirect fault checks while fixture controls remain available', () => {
  const environment = {
    PATH: '/tools',
    PIPED_ENV_FILE: '/production/.env',
    PIPED_DATABASE_DSN: 'must-not-reach-a-test',
    PIPED_ENCRYPTION_KEY: 'private-key',
    PIPED_TEST_DATABASE_CONFIG: '/fixture/database.json',
    PIPED_WASI_COVERAGE_PROFILE: '/fixture/sdk.out',
  };
  expect(
    isolateDeploymentEnvironment(environment, ['PIPED_DATABASE_DSN', 'PIPED_ENCRYPTION_KEY']),
  ).toEqual({
    PATH: '/tools',
    PIPED_TEST_DATABASE_CONFIG: '/fixture/database.json',
    PIPED_WASI_COVERAGE_PROFILE: '/fixture/sdk.out',
  });
  expect(environment.PIPED_DATABASE_DSN).toBe('must-not-reach-a-test');
  expect(isolateDeploymentEnvironment({}, [])).toEqual({});
});
