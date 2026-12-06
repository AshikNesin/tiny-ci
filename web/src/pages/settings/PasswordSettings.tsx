import { KeyRound, Loader2 } from "lucide-react";
import { z } from "zod";
import { Button } from "@groot/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@groot/ui/card";
import { Form, FormField } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { useAction } from "@groot/shell/lib/feedback";
import { useAuthStore } from "@groot/shell/store/auth";
import { tinyCi } from "@/lib/tinyCi";

const schema = z
  .object({
    current: z.string().min(1, "Enter the current password"),
    next: z.string().min(8, "Use at least 8 characters"),
    confirm: z.string(),
  })
  .refine((v) => v.next === v.confirm, {
    message: "Passwords do not match",
    path: ["confirm"],
  });

/** Settings → Admin password: change the one password tiny-ci has. */
export function PasswordSettings() {
  const logout = useAuthStore((s) => s.logout);
  const change = useAction(
    (v: { current: string; next: string }) => tinyCi.changePassword(v.current, v.next),
    {
      success: {
        title: "Password changed",
        description: "Sign in again with the new password.",
      },
      errorTitle: "Could not change the password",
      fallback: "Unable to change the password",
      onSuccess: () => void logout(),
    },
  );

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <KeyRound className="size-4" /> Admin password
        </CardTitle>
        <CardDescription>
          The one password that signs in to this tiny-ci. Changing it signs you out everywhere.
        </CardDescription>
      </CardHeader>
      <Form
        schema={schema}
        defaultValues={{ current: "", next: "", confirm: "" }}
        onSubmit={async (v) => {
          await change.run({ current: v.current, next: v.next });
        }}
        className="mt-0"
      >
        <CardContent className="space-y-4">
          <FormField name="current" label="Current password">
            <Input type="password" autoComplete="current-password" autoFocus />
          </FormField>
          <FormField name="next" label="New password">
            <Input type="password" autoComplete="new-password" placeholder="••••••••" />
          </FormField>
          <FormField name="confirm" label="Confirm new password">
            <Input type="password" autoComplete="new-password" />
          </FormField>
        </CardContent>
        <div className="px-6 pb-6 pt-4">
          <Button type="submit" disabled={change.isPending}>
            {change.isPending ? <Loader2 className="animate-spin" /> : <KeyRound />}
            Change password
          </Button>
        </div>
      </Form>
    </Card>
  );
}
