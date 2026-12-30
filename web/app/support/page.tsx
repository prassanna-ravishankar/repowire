import Policy, { policyMetadata } from "@/components/policy/Policy";

export const metadata = policyMetadata("support");

export default function Page() {
  return <Policy page="support" />;
}
