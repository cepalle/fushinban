// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { Play } from 'lucide-react';
import { api, getErrorMessage } from '../../api/client';
import type { ValidationResult } from '../../api/types';
import { ValidationResultPanel } from './ValidationResultPanel';
import { Trans } from '../../i18n/Trans';
import { msg, t } from '../../i18n/i18n';

const SAMPLE_CFG = `define timeperiod {
    timeperiod_name 24x7
    monday          00:00-24:00
}

define command {
    command_name check_dummy
    command_line builtin://check_dummy $ARG1$ $ARG2$
}

define host {
    host_name           api-edge-01
    address             10.0.5.10
    check_command       check_dummy!0!OK
    check_period        24x7
    notification_period 24x7
    business_impact     4
}

define service {
    host_name           api-edge-01
    service_description Edge BP
    check_command       bp_rule!api-edge-01
    check_period        24x7
    notification_period 24x7
}`;

export const ValidatorSandbox: React.FC = () => {
  const [text, setText] = useState(SAMPLE_CFG);
  const [valResult, setValResult] = useState<ValidationResult | null>(null);

  const validateMutation = useMutation({
    mutationFn: (content: string) => api.validateConfig(content),
    onSuccess: (res) => setValResult(res),
  });

  return (
    <div className="grid grid-cols-1 gap-6 xl:grid-cols-2">
      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3">
        <div className="flex items-center justify-between">
          <h2 className="text-base font-semibold">{t('Nagios/Shinken .cfg Validator Sandbox')}</h2>
          <button
            type="button"
            onClick={() => validateMutation.mutate(text)}
            disabled={validateMutation.isPending}
            className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5" aria-hidden="true" />{' '}
            {validateMutation.isPending ? t('Validating…') : t('Validate')}
          </button>
        </div>
        <textarea
          aria-label={t('Validator sandbox configuration text')}
          rows={16}
          value={text}
          onChange={(e) => setText(e.target.value)}
          className="w-full rounded-xl border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
        />
      </div>

      <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
        <h2 className="text-base font-semibold">{t('Validation Output')}</h2>
        {validateMutation.error && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {getErrorMessage(validateMutation.error, t('Validation request failed'))}
          </div>
        )}
        {!valResult ? (
          <div className="py-16 text-center text-sm text-slate-600 dark:text-slate-400">
            <Trans
              message={msg('Click {button} to compile and verify inheritance, parent cycles, and check_command bp_rule!syntax.')}
              values={{
                button: <strong>{t('Validate')}</strong>,
              }}
            />
          </div>
        ) : (
          <ValidationResultPanel result={valResult} />
        )}
      </div>
    </div>
  );
};
