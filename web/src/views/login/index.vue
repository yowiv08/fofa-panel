<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage, type FormInstance, type FormRules } from "element-plus";
import { api, ApiError, type PanelCredentials } from "@/api/panel";
import { illustration } from "./utils/static";
import RadarIcon from "~icons/ri/radar-line";
import ShieldIcon from "~icons/ri/shield-keyhole-line";

defineOptions({ name: "Login" });
const route = useRoute();
const router = useRouter();
const session = ref<Awaited<ReturnType<typeof api.session>> | null>(null);
const form = reactive({ username: "", password: "", confirm_password: "" });
const formRef = ref<FormInstance>();
const checkingSession = ref(true);
const submitting = ref(false);
const sessionError = ref("");
const submitError = ref("");
const isSetup = computed(() => session.value?.initialized === false);
const errorMessage = computed(() => sessionError.value || submitError.value);
const rules: FormRules = {
  username: [
    {
      required: true,
      whitespace: true,
      message: "请输入管理员用户名",
      trigger: "blur"
    },
    {
      validator: (_rule, value: string, callback) => {
        const username = value.trim();
        callback(
          [...username].length > 64 || /\p{Cc}/u.test(username)
            ? new Error("用户名最多 64 个字符，不能包含控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  password: [
    { required: true, message: "请输入密码", trigger: "blur" },
    {
      validator: (_rule, value: string, callback) => {
        const length = [...value].length;
        callback(
          isSetup.value &&
            (length < 8 ||
              length > 128 ||
              !value.trim() ||
              /\p{Cc}/u.test(value))
            ? new Error("密码须为 8–128 个字符，不能全为空白或包含控制字符")
            : undefined
        );
      },
      trigger: "blur"
    }
  ],
  confirm_password: [
    {
      validator: (_rule, value: string, callback) => {
        if (!isSetup.value) callback();
        else if (!value) callback(new Error("请再次输入密码"));
        else if (value !== form.password)
          callback(new Error("两次输入的密码不一致"));
        else callback();
      },
      trigger: "blur"
    }
  ]
};
let sessionRequest: Promise<void> | undefined;

function redirectAfterLogin() {
  const redirect =
    typeof route.query.redirect === "string" &&
    route.query.redirect.startsWith("/") &&
    !route.query.redirect.startsWith("//") &&
    !route.query.redirect.startsWith("/login")
      ? route.query.redirect
      : "/welcome";
  return router.replace(redirect);
}

function loadSession(): Promise<void> {
  if (sessionRequest) return sessionRequest;
  checkingSession.value = true;
  sessionError.value = "";
  submitError.value = "";
  sessionRequest = (async () => {
    try {
      session.value = await api.session();
      if (session.value.authenticated) await redirectAfterLogin();
      await nextTick();
      formRef.value?.clearValidate();
    } catch (error) {
      sessionError.value =
        error instanceof Error ? error.message : "无法读取登录状态，请重试";
    } finally {
      checkingSession.value = false;
      sessionRequest = undefined;
    }
  })();
  return sessionRequest;
}

async function submit() {
  if (
    submitting.value ||
    checkingSession.value ||
    sessionError.value ||
    !session.value ||
    !formRef.value
  )
    return;
  // Lock before asynchronous form validation so Enter and clicking cannot
  // submit the same setup/login twice.
  submitting.value = true;
  submitError.value = "";
  const creating = isSetup.value;
  try {
    if (!(await formRef.value.validate().catch(() => false))) return;
    const credentials: PanelCredentials = {
      username: form.username.trim(),
      password: form.password
    };
    session.value = creating
      ? await api.setup(credentials)
      : await api.login(credentials);
    form.password = "";
    form.confirm_password = "";
    ElMessage.success(creating ? "管理员账号已创建" : "登录成功");
    await redirectAfterLogin();
  } catch (error) {
    if (
      creating &&
      error instanceof ApiError &&
      error.code === "already_initialized"
    ) {
      form.password = "";
      form.confirm_password = "";
      await loadSession();
      if (!sessionError.value && !session.value?.authenticated) {
        submitError.value =
          "管理员账号已在其他页面创建，请使用现有管理员账号登录。";
      }
    } else {
      submitError.value =
        error instanceof Error ? error.message : "登录失败，请重试";
    }
  } finally {
    submitting.value = false;
  }
}

onMounted(() => {
  void loadSession();
});
</script>
<template>
  <main class="connection-page">
    <section class="connection-brand">
      <div class="brand-name">
        <IconifyIconOffline :icon="RadarIcon" /><strong
          >FOFA <span>CONSOLE</span></strong
        >
      </div>
      <div class="brand-content">
        <illustration class="connection-illustration" />
      </div>
    </section>
    <section class="connection-form-side">
      <div class="connection-form">
        <div class="connection-icon">
          <IconifyIconOffline :icon="ShieldIcon" />
        </div>
        <h2>
          {{
            checkingSession
              ? "正在读取登录状态"
              : sessionError
                ? "登录状态读取失败"
                : isSetup
                  ? "创建管理员账号"
                  : "登录 FOFA 面板"
          }}
        </h2>
        <p v-if="isSetup" class="connection-intro">
          首次使用，请设置管理员用户名和密码。
        </p>
        <el-skeleton
          v-if="checkingSession"
          :rows="5"
          animated
          aria-label="正在读取登录状态"
          data-testid="login-loading"
        />
        <el-alert
          v-if="errorMessage"
          :title="errorMessage"
          type="error"
          show-icon
          :closable="false"
          class="connection-error"
          data-testid="login-error"
        />
        <el-button
          v-if="sessionError && !checkingSession"
          type="primary"
          class="connect-button"
          data-testid="login-retry"
          @click="loadSession"
          >重新读取登录状态</el-button
        >
        <el-form
          v-if="session && !checkingSession && !sessionError"
          ref="formRef"
          :model="form"
          :rules="rules"
          label-position="top"
          :disabled="submitting"
          @submit.prevent="submit"
        >
          <el-form-item
            label="管理员用户名"
            prop="username"
            for="login-username"
          >
            <el-input
              id="login-username"
              v-model="form.username"
              type="text"
              placeholder="输入管理员用户名"
              data-testid="login-username"
              autocomplete="username"
            />
          </el-form-item>
          <el-form-item label="密码" prop="password" for="login-password">
            <el-input
              id="login-password"
              v-model="form.password"
              type="text"
              autocomplete="off"
              placeholder="输入密码"
              data-testid="login-password"
            />
            <p v-if="isSetup" class="field-hint">
              使用 8–128 个字符，不能全为空白或包含控制字符。
            </p>
          </el-form-item>
          <el-form-item
            v-if="isSetup"
            label="重复密码"
            prop="confirm_password"
            for="login-confirm-password"
          >
            <el-input
              id="login-confirm-password"
              v-model="form.confirm_password"
              type="text"
              autocomplete="off"
              placeholder="再次输入密码"
              data-testid="login-confirm-password"
            />
          </el-form-item>
          <el-button
            native-type="submit"
            type="primary"
            size="large"
            :loading="submitting"
            class="connect-button"
            data-testid="login-submit"
            >{{ isSetup ? "创建管理员并进入面板" : "登录面板" }}
            <span v-if="!submitting">→</span></el-button
          >
        </el-form>
      </div>
    </section>
  </main>
</template>
<style scoped lang="scss">
.connection-page {
  display: grid;
  grid-template-columns: minmax(360px, 0.95fr) 1.05fr;
  min-height: 100vh;
  color: #1e293b;
  background: #f8fafc;
}

.connection-brand {
  position: relative;
  display: flex;
  flex-direction: column;
  padding: 40px 48px;
  overflow: hidden;
  color: white;
  background: #142a4b;
}

.brand-name {
  display: flex;
  gap: 12px;
  align-items: center;
  font-size: 28px;
}

.brand-name strong {
  font-size: 23px;
  letter-spacing: 1px;
}

.brand-name span {
  margin-left: 5px;
  font-size: 15px;
  font-weight: 400;
  opacity: 0.7;
}

.brand-content {
  padding: 48px 0 24px;
  margin: auto 0;
}

.connection-illustration {
  display: block;
  width: 80%;
  max-width: 380px;
  height: 240px;
  margin: 20px auto 0;
  opacity: 0.95;
}

.connection-form-side {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 64px 32px;
}

.connection-form {
  width: 100%;
  max-width: 420px;
}

.connection-icon {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 46px;
  height: 46px;
  margin-bottom: 24px;
  font-size: 25px;
  color: #409eff;
  background: #eaf2fe;
  border-radius: 12px;
}

.connection-form h2 {
  font-size: 28px;
  font-weight: 650;
}

.connection-intro {
  margin: 12px 0 30px;
  font-size: 14px;
  line-height: 1.7;
  color: #7b8796;
}

.connect-button {
  width: 100%;
  height: 46px;
  margin-top: 14px;
}

.connect-button span {
  margin-left: 16px;
}

.connection-error {
  margin-bottom: 8px;
}

@media (width <= 850px) {
  .connection-page {
    grid-template-columns: 1fr;
  }

  .connection-brand {
    display: none;
  }

  .connection-form-side {
    min-height: 100vh;
    padding: 40px 24px 70px;
  }
}
</style>
