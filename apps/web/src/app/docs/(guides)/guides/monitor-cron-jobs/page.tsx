import type { Metadata } from "next";
import { CodeBlock, CodeTabs } from "@/features/docs/docs-code";
import { request } from "@/features/docs/docs-examples";
import { A, Article, Block, C, Callout, Endpoint, Eyebrow, Fields, H2, Lead, P, Step, Steps, Title } from "@/features/docs/docs-ui";

export const metadata: Metadata = {
  title: "Watch backups and cron jobs",
  description: "Have a scheduled job report to Qnetward when it finishes, and get an alert when it fails or stops running.",
};

const toc = [
  { id: "how-it-works", label: "How it works" },
  { id: "steps", label: "Steps" },
  { id: "what-counts", label: "What counts as down" },
];

export default function MonitorCronJobs() {
  return (
    <Article toc={toc}>
      <Eyebrow>Monitoring</Eyebrow>
      <Title>Watch backups and cron jobs</Title>
      <Lead>A backup that stops running makes no noise. A heartbeat monitor turns that silence into an alert.</Lead>

      <H2 id="how-it-works">How it works</H2>
      <P>
        Other monitors call your servers. A heartbeat waits to be called: your job requests a private address when it finishes, and if
        the call doesn&apos;t come in time, the monitor goes down and you are alerted. Nothing has to be opened in your firewall.
      </P>

      <H2 id="steps">Steps</H2>
      <Steps>
        <Step title="Create the heartbeat">
          <P>
            Do it on the <A href="/monitors">Monitors</A> page, or from code. The answer has a <C>heartbeat_url</C>.
          </P>
          <Endpoint method="POST" path="/api/monitors" />
          <Block>
            <CodeTabs
              examples={request("POST", "/api/monitors", {
                name: "Nightly backup",
                protocol: "heartbeat",
                interval_seconds: 86400,
                grace_seconds: 3600,
              })}
            />
          </Block>
          <Fields
            rows={[
              { name: "interval_seconds", type: "integer", required: true, children: <>How often the job runs, from a minute to 31 days.</> },
              { name: "grace_seconds", type: "integer", children: <>How late it may be. Leave room for slow nights. 300 when left out.</> },
            ]}
          />
        </Step>

        <Step title="Call it from the job">
          <P>
            End the crontab line with a request to the address. Adding <C>$?</C> sends the job&apos;s exit code, so a backup that ran but
            failed is reported too.
          </P>
          <Block>
            <CodeBlock title="crontab" lang="bash" code={`0 3 * * * /usr/local/bin/backup.sh; curl -fsS -m 10 --retry 5 https://your-console/api/heartbeat/<token>/$?`} />
          </Block>
          <Callout title="Keep the address private">Anyone who has it can report for the job. It needs no API key, so don&apos;t publish it.</Callout>
        </Step>

        <Step title="Time it, if you like">
          <P>
            Call <C>/start</C> when the job begins, and the console shows how long each run took, and that one is running now.
          </P>
          <Block>
            <CodeBlock
              title="backup.sh"
              lang="bash"
              code={`BEAT=https://your-console/api/heartbeat/<token>

curl -fsS -m 10 "$BEAT/start"
pg_dump shop | gzip > /backups/shop.sql.gz
curl -fsS -m 10 --retry 5 "$BEAT/$?"`}
            />
          </Block>
        </Step>
      </Steps>

      <H2 id="what-counts">What counts as down</H2>
      <Fields
        rows={[
          { name: "No call", children: <>The interval and the grace period passed since the last one. The clock starts with the first call, so a new monitor waits quietly.</> },
          { name: "/fail", children: <>The job says it failed. The alert goes out at once.</> },
          { name: "/<exit code>", children: <><C>0</C> is a success, anything else a failure.</> },
        ]}
      />
      <P>
        The next successful call brings it back up. Alerts go to the same email and channels as your other monitors, and{" "}
        <A href="/maintenance">maintenance windows</A> quiet them the same way.
      </P>
    </Article>
  );
}
